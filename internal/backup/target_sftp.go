package backup

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// SFTPConfig is a folder on another machine, reached over SSH's file
// transfer. Most NAS devices offer it without anything to mount.
type SFTPConfig struct {
	Host string `json:"host"`
	Port int    `json:"port,omitempty"` // 22
	User string `json:"user"`
	// Password or PrivateKey (PEM or OpenSSH, without a passphrase).
	Password   string `json:"password,omitempty"`
	PrivateKey string `json:"privateKey,omitempty"`
	// Path is the folder: absolute, or relative to where the user lands.
	Path string `json:"path"`
	// HostKey is the server's public key ("ssh-ed25519 AAAA…"), confirmed
	// by a person when the location is saved. Any other key is refused.
	HostKey string `json:"hostKey"`
}

func (c SFTPConfig) addr() string { return net.JoinHostPort(c.Host, strconv.Itoa(c.Port)) }

func (c SFTPConfig) validateHost() error {
	if c.Host == "" || strings.ContainsAny(c.Host, " /@\\") {
		return errors.New("the host must be a name or an address, such as nas.example.com")
	}
	if c.Port < 1 || c.Port > 65535 {
		return errors.New("the port must be 1–65535")
	}
	return nil
}

func (c SFTPConfig) Validate() error {
	if err := c.validateHost(); err != nil {
		return err
	}
	switch {
	case c.User == "":
		return errors.New("the user is missing")
	case c.Password == "" && c.PrivateKey == "":
		return errors.New("a password or a private key is missing")
	case c.Path == "" || c.Path == "/" || c.Path != path.Clean(c.Path) || strings.HasPrefix(c.Path, ".."):
		return errors.New("the folder must be a path on that server, such as backups/passify")
	}
	if c.PrivateKey != "" {
		if _, err := c.signer(); err != nil {
			return err
		}
	}
	if c.HostKey != "" {
		if _, err := parseHostKey(c.HostKey); err != nil {
			return err
		}
	}
	return nil
}

func (c SFTPConfig) signer() (ssh.Signer, error) {
	s, err := ssh.ParsePrivateKey([]byte(strings.TrimSpace(c.PrivateKey) + "\n"))
	var locked *ssh.PassphraseMissingError
	if errors.As(err, &locked) {
		return nil, errors.New("the private key has a passphrase; use a key without one, made just for backups")
	}
	if err != nil {
		return nil, errors.New("the private key can't be read; paste the whole file, from BEGIN to END")
	}
	return s, nil
}

func parseHostKey(s string) (ssh.PublicKey, error) {
	k, _, _, _, err := ssh.ParseAuthorizedKey([]byte(s))
	if err != nil {
		return nil, errors.New(`the host key must look like "ssh-ed25519 AAAA…"`)
	}
	return k, nil
}

// HostKey is a server's identity as people compare it.
type HostKey struct {
	Key         string `json:"hostKey"`     // ssh-ed25519 AAAA…
	Fingerprint string `json:"fingerprint"` // SHA256:…, as ssh and ssh-keygen -l show it
}

func hostKeyOf(k ssh.PublicKey) HostKey {
	return HostKey{Key: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k))), Fingerprint: ssh.FingerprintSHA256(k)}
}

// Fingerprint is the pinned key's fingerprint, "" without one.
func (c SFTPConfig) Fingerprint() string {
	k, err := parseHostKey(c.HostKey)
	if err != nil {
		return ""
	}
	return ssh.FingerprintSHA256(k)
}

// scanAlgorithms puts first the key people see most: ssh and most NAS panels
// show the Ed25519 fingerprint.
var scanAlgorithms = []string{ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}

// ScanHostKey asks a server for its key. It never signs in.
func ScanHostKey(ctx context.Context, host string, port int) (HostKey, error) {
	c := SFTPConfig{Host: strings.TrimSpace(host), Port: port}
	if c.Port == 0 {
		c.Port = 22
	}
	if err := c.validateHost(); err != nil {
		return HostKey{}, err
	}
	var got ssh.PublicKey
	seen := errors.New("seen")
	conn, err := dialSSH(ctx, c.addr(), &ssh.ClientConfig{User: "passify", HostKeyAlgorithms: scanAlgorithms, HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
		got = k
		return seen
	}})
	if err == nil {
		conn.Close()
	}
	if got == nil {
		return HostKey{}, err
	}
	return hostKeyOf(got), nil
}

const sftpFlushEvery = 64 << 20

const sshHandshakeTimeout = 30 * time.Second

type sshConn struct {
	*ssh.Client
	raw net.Conn
}

func (c *sshConn) Close() error {
	// The raw connection first: a polite goodbye hangs on a dead one.
	err := c.raw.Close()
	_ = c.Client.Close()
	return err
}

func dialSSH(ctx context.Context, addr string, cfg *ssh.ClientConfig) (*sshConn, error) {
	d := net.Dialer{Timeout: 15 * time.Second}
	raw, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, &targetError{code: codeUnreachable, msg: "can't reach " + addr, err: err}
	}
	defer context.AfterFunc(ctx, func() { _ = raw.SetDeadline(time.Unix(1, 0)) })()
	_ = raw.SetDeadline(time.Now().Add(sshHandshakeTimeout))
	conn, chans, reqs, err := ssh.NewClientConn(raw, addr, cfg)
	if err != nil {
		raw.Close()
		return nil, err
	}
	_ = raw.SetDeadline(time.Time{})
	return &sshConn{ssh.NewClient(conn, chans, reqs), raw}, nil
}

// sftpTarget keeps one connection open between calls, and makes a new one
// when it broke. Not for use by several goroutines at once.
type sftpTarget struct {
	cfg   SFTPConfig
	stall time.Duration
	conn  *sshConn
	c     *sftp.Client
	watch atomic.Pointer[watchdog] // of the call that runs now
}

func newSFTP(c SFTPConfig) *sftpTarget { return &sftpTarget{cfg: c, stall: stallAfter} }

func (t *sftpTarget) connect(ctx context.Context) error {
	if t.c != nil {
		return nil
	}
	want, err := parseHostKey(t.cfg.HostKey)
	if err != nil {
		return &targetError{code: codeHostKey, msg: "the server's host key was never confirmed; open the location and check it"}
	}
	cfg := &ssh.ClientConfig{User: t.cfg.User, HostKeyAlgorithms: []string{want.Type()}}
	if want.Type() == ssh.KeyAlgoRSA {
		cfg.HostKeyAlgorithms = []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}
	}
	changed := ""
	cfg.HostKeyCallback = func(_ string, _ net.Addr, k ssh.PublicKey) error {
		if string(k.Marshal()) != string(want.Marshal()) {
			changed = ssh.FingerprintSHA256(k)
			return errors.New("host key mismatch")
		}
		return nil
	}
	if t.cfg.PrivateKey != "" {
		s, err := t.cfg.signer()
		if err != nil {
			return &targetError{code: codeDenied, msg: err.Error()}
		}
		cfg.Auth = append(cfg.Auth, ssh.PublicKeys(s))
	}
	if t.cfg.Password != "" {
		cfg.Auth = append(cfg.Auth, ssh.Password(t.cfg.Password),
			// Many NAS devices ask for the password this way instead.
			ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
				out := make([]string, len(questions))
				for i := range out {
					out[i] = t.cfg.Password
				}
				return out, nil
			}))
	}
	conn, err := dialSSH(ctx, t.cfg.addr(), cfg)
	var neg *ssh.AlgorithmNegotiationError
	switch {
	case err == nil:
	case changed != "":
		return &targetError{code: codeHostKey, msg: fmt.Sprintf("the server's host key changed: it was %s, now it is %s. If you replaced or reinstalled that server, open the location and confirm the new key; if not, someone may be posing as it", t.cfg.Fingerprint(), changed)}
	case errors.As(err, &neg) && neg.What == "host key":
		return &targetError{code: codeHostKey, msg: "the server no longer offers the confirmed host key (" + t.cfg.Fingerprint() + "). If you reinstalled that server, open the location and confirm the new key"}
	case strings.Contains(err.Error(), "unable to authenticate"),
		// OpenSSH offers to ask for the password, then turns that down too.
		strings.Contains(err.Error(), "unexpected message type 51"):
		return &targetError{code: codeDenied, msg: "the server refused the user, password or key"}
	case ctx.Err() != nil:
		return ctx.Err()
	case errCode(err) != "":
		return err
	default:
		return &targetError{code: codeUnreachable, msg: "no SSH connection to " + t.cfg.addr(), err: err}
	}
	// Opening the file channel can hang like anything else.
	_ = conn.raw.SetDeadline(time.Now().Add(sshHandshakeTimeout))
	c, err := t.openSFTP(conn.Client)
	if err != nil {
		conn.Close()
		return &targetError{code: codeDenied, msg: "the server lets the user in but offers no SFTP; turn it on there", err: err}
	}
	_ = conn.raw.SetDeadline(time.Time{})
	t.conn, t.c = conn, c
	return nil
}

// openSFTP is sftp.NewClient, except that every answer of the server counts as
// progress. What was read from the file doesn't tell: the client reads 2 MB
// ahead, which take a slow line minutes. Nor does traffic on the connection:
// a server whose disk hangs still answers keepalives.
func (t *sftpTarget) openSFTP(conn *ssh.Client) (*sftp.Client, error) {
	s, err := conn.NewSession()
	if err != nil {
		return nil, err
	}
	in, err := s.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := s.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := s.RequestSubsystem("sftp"); err != nil {
		return nil, err
	}
	return sftp.NewClientPipe(answers{out, &t.watch}, in, sftp.UseConcurrentWrites(true))
}

type answers struct {
	io.Reader
	watch *atomic.Pointer[watchdog]
}

func (a answers) Read(b []byte) (int, error) {
	n, err := a.Reader.Read(b)
	if w := a.watch.Load(); n > 0 && w != nil {
		w.alive()
	}
	return n, err
}

func (t *sftpTarget) Close() error {
	if t.conn != nil {
		_ = t.conn.Close()
		_ = t.c.Close()
	}
	t.conn, t.c = nil, nil
	return nil
}

// begin connects and starts the clock. end stops it and picks the clearest
// error; after a broken connection the next call makes a new one.
func (t *sftpTarget) begin(ctx context.Context) (w *watchdog, end func(error) error, err error) {
	if err := t.connect(ctx); err != nil {
		return nil, nil, err
	}
	conn := t.conn
	w = newWatchdog(t.stall, func() { conn.Close() })
	t.watch.Store(w)
	unhook := context.AfterFunc(ctx, func() { conn.Close() })
	return w, func(err error) error {
		unhook()
		fired := w.stop()
		switch {
		case fired:
			t.Close()
			return w.err("the server")
		case ctx.Err() != nil:
			t.Close()
			return ctx.Err()
		case err == nil, errors.Is(err, errNotThere), errCode(err) != "":
			return err
		}
		var status *sftp.StatusError
		if errors.As(err, &status) || errors.Is(err, fs.ErrPermission) || errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrExist) {
			return sftpError(err)
		}
		if errors.Is(err, sftp.ErrSSHFxConnectionLost) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) || isNetError(err) {
			t.Close()
			return &targetError{code: codeUnreachable, msg: "the connection broke", err: err}
		}
		return err
	}, nil
}

func isNetError(err error) bool {
	var ne net.Error
	return errors.As(err, &ne)
}

func sftpError(err error) error {
	var status *sftp.StatusError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return errNotThere
	case errors.Is(err, fs.ErrPermission):
		return &targetError{code: codeDenied, msg: "the user may not do that in the folder", err: err}
	case errors.As(err, &status) && (status.Code == 14 || status.Code == 15): // later protocol versions say so
		return &targetError{code: codeFull, msg: "the server is full", err: err}
	}
	return err
}

func (t *sftpTarget) at(name string) string { return path.Join(t.cfg.Path, name) }

// base makes sure the folder itself exists: when a disk of the NAS is
// missing, its folders are too, and nothing may be written in their place.
func (t *sftpTarget) base() error {
	st, err := t.c.Stat(t.cfg.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return &targetError{code: codeNotMounted, msg: "the folder " + t.cfg.Path + " doesn't exist on the server"}
	}
	if err == nil && !st.IsDir() {
		return errors.New(t.cfg.Path + " is not a folder")
	}
	return err
}

// prepare creates the folder, when the location is saved or tested.
func (t *sftpTarget) prepare(ctx context.Context) error {
	_, end, err := t.begin(ctx)
	if err != nil {
		return err
	}
	return end(t.c.MkdirAll(t.cfg.Path))
}

func (t *sftpTarget) Put(ctx context.Context, name, local string) error {
	src, err := os.Open(local)
	if err != nil {
		return err
	}
	defer src.Close()
	st, err := src.Stat()
	if err != nil {
		return err
	}
	w, end, err := t.begin(ctx)
	if err != nil {
		return err
	}
	return end(t.put(t.at(name), src, st.Size(), w))
}

func (t *sftpTarget) put(p string, src *os.File, size int64, w *watchdog) (err error) {
	if err := t.base(); err != nil {
		return err
	}
	_, canAsk := t.c.HasExtension("statvfs@openssh.com")
	if canAsk {
		if v, err := t.c.StatVFS(t.cfg.Path); err == nil && v.Blocks > 0 && v.Bavail*v.Frsize < uint64(size) {
			return &targetError{code: codeFull, msg: fmt.Sprintf("the server is full: the file needs %s and %s is free", human(uint64(size)), human(v.Bavail*v.Frsize))}
		}
	}
	dir := path.Dir(p)
	if err := t.c.MkdirAll(dir); err != nil {
		return fmt.Errorf("make the folder %s: %w", dir, err)
	}
	tmp := path.Join(dir, "."+path.Base(p)+partialSuffix)
	defer func() {
		if err == nil {
			return
		}
		// A plain "Failure" is all most servers say. Ask for the reason.
		var status *sftp.StatusError
		if errors.As(err, &status) && canAsk && errCode(sftpError(err)) == "" {
			if v, verr := t.c.StatVFS(t.cfg.Path); verr == nil {
				var there uint64
				if st, serr := t.c.Stat(tmp); serr == nil {
					there = uint64(st.Size())
				}
				switch free := v.Bavail * v.Frsize; {
				case v.Flag&1 != 0:
					err = &targetError{code: codeDenied, msg: "the server's folder is read-only", err: err}
				case v.Blocks > 0 && (free < 1<<20 || free+there < uint64(size)):
					err = &targetError{code: codeFull, msg: "the server is full", err: err}
				}
			}
		}
		_ = t.c.Remove(tmp)
		if dir != t.cfg.Path {
			_ = t.c.RemoveDirectory(dir) // only when nothing else is in it
		}
	}()
	f, err := t.c.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		return err
	}
	_, canSync := t.c.HasExtension("fsync@openssh.com")
	for left := size; left > 0 && err == nil; {
		// Flushed in parts: one flush of a huge file is a long silence.
		var n int64
		n, err = f.ReadFrom(&io.LimitedReader{R: src, N: min(left, sftpFlushEvery)})
		w.touch()
		if err == nil && n == 0 {
			err = errors.New("the backup got shorter while it was sent")
		}
		left -= n
		if canSync && err == nil {
			err = f.Sync()
			w.touch()
		}
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	st, err := t.c.Stat(tmp)
	if err != nil {
		return err
	}
	if st.Size() != size {
		return fmt.Errorf("the copy is %d bytes, the backup %d", st.Size(), size)
	}
	if _, ok := t.c.HasExtension("posix-rename@openssh.com"); ok {
		return t.c.PosixRename(tmp, p)
	}
	_ = t.c.Remove(p)
	return t.c.Rename(tmp, p)
}

func (t *sftpTarget) Open(ctx context.Context, name string) (io.ReadCloser, error) {
	w, end, err := t.begin(ctx)
	if err != nil {
		return nil, err
	}
	f, err := t.c.Open(t.at(name))
	if err != nil {
		return nil, end(err)
	}
	w.pause()
	// Large reads go out as many requests at once, so distance costs little.
	return &watchedBody{r: bufio.NewReaderSize(f, 1<<20), w: w, what: "the server", end: func() error {
		err := f.Close()
		return end(err)
	}}, nil
}

func (t *sftpTarget) Delete(ctx context.Context, name string) error {
	_, end, err := t.begin(ctx)
	if err != nil {
		return err
	}
	p := t.at(name)
	if err := t.c.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return end(err)
	}
	if dir := path.Dir(p); dir != t.cfg.Path {
		_ = t.c.RemoveDirectory(dir) // only when that was the run's last file
	}
	return end(nil)
}

func (t *sftpTarget) List(ctx context.Context) ([]Object, error) {
	w, end, err := t.begin(ctx)
	if err != nil {
		return nil, err
	}
	out, err := t.list(w)
	return out, end(err)
}

func (t *sftpTarget) list(w *watchdog) ([]Object, error) {
	if err := t.base(); err != nil {
		return nil, err
	}
	var out []Object
	for _, k := range []Kind{System, Apps} {
		runs, err := t.c.ReadDir(t.at(string(k)))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, r := range runs {
			if !r.IsDir() || !runIDRe.MatchString(r.Name()) {
				continue
			}
			w.touch()
			files, err := t.c.ReadDir(t.at(string(k) + "/" + r.Name()))
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			for _, f := range files {
				if f.Mode().IsRegular() {
					out = append(out, Object{Key: string(k) + "/" + r.Name() + "/" + f.Name(), Size: f.Size(), LastModified: f.ModTime()})
				}
			}
		}
	}
	return out, nil
}

func (t *sftpTarget) Check(ctx context.Context) error { return probe(ctx, t) }
