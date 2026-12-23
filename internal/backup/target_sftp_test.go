package backup

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// sshStandIn is a small SFTP server on this machine.
type sshStandIn struct {
	addr     *net.TCPAddr
	mu       sync.Mutex
	hostKey  ssh.Signer
	password string
	userKey  ssh.PublicKey
	prompt   bool // ask for the password interactively, as many NAS do
	noSFTP   bool
	readOnly bool
}

func newKey(t *testing.T) (ssh.Signer, string) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	b, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	return s, string(pem.EncodeToMemory(b))
}

func startSSH(t *testing.T) *sshStandIn {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	k, _ := newKey(t)
	s := &sshStandIn{addr: l.Addr().(*net.TCPAddr), hostKey: k, password: "right"}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()
	return s
}

func (s *sshStandIn) serve(raw net.Conn) {
	defer raw.Close()
	s.mu.Lock()
	cfg := &ssh.ServerConfig{}
	password, userKey := s.password, s.userKey
	if s.prompt {
		cfg.KeyboardInteractiveCallback = func(_ ssh.ConnMetadata, ask ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			a, err := ask("", "", []string{"Password: "}, []bool{false})
			if err != nil || len(a) != 1 || a[0] != password {
				return nil, errors.New("no")
			}
			return nil, nil
		}
	} else {
		cfg.PasswordCallback = func(_ ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
			if string(p) != password {
				return nil, errors.New("no")
			}
			return nil, nil
		}
	}
	if userKey != nil {
		cfg.PublicKeyCallback = func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			if !bytes.Equal(k.Marshal(), userKey.Marshal()) {
				return nil, errors.New("no")
			}
			return nil, nil
		}
	}
	cfg.AddHostKey(s.hostKey)
	noSFTP, readOnly := s.noSFTP, s.readOnly
	s.mu.Unlock()
	_, chans, reqs, err := ssh.NewServerConn(raw, cfg)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		ch, reqs, err := nc.Accept()
		if err != nil {
			return
		}
		go func() {
			for r := range reqs {
				ok := r.Type == "subsystem" && !noSFTP
				r.Reply(ok, nil)
				if !ok {
					continue
				}
				var opts []sftp.ServerOption
				if readOnly {
					opts = append(opts, sftp.ReadOnly())
				}
				srv, err := sftp.NewServer(ch, opts...)
				if err != nil {
					return
				}
				go func() { srv.Serve(); ch.Close() }()
			}
		}()
	}
}

func (s *sshStandIn) set(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
}

func (s *sshStandIn) config(root string) SFTPConfig {
	return SFTPConfig{Host: "127.0.0.1", Port: s.addr.Port, User: "backup", Password: "right", Path: root,
		HostKey: hostKeyOf(s.hostKey.PublicKey()).Key}
}

// badLink forwards connections and misbehaves on demand.
type badLink struct {
	port int
	mu   sync.Mutex
	hang bool          // forward nothing more
	cut  int           // break the connection after so many bytes
	rate time.Duration // wait per 32 KB
}

func startLink(t *testing.T, to string) *badLink {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	b := &badLink{port: l.Addr().(*net.TCPAddr).Port}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			up, err := net.Dial("tcp", to)
			if err != nil {
				c.Close()
				continue
			}
			go b.copy(up, c)
			go b.copy(c, up)
		}
	}()
	return b
}

func (b *badLink) copy(dst, src net.Conn) {
	defer dst.Close()
	defer src.Close()
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if err != nil {
			return
		}
		b.mu.Lock()
		hang, rate, cut := b.hang, b.rate, false
		if b.cut > 0 {
			if b.cut -= n; b.cut <= 0 {
				b.cut, cut = 0, true
			}
		}
		b.mu.Unlock()
		if cut {
			return
		}
		if hang {
			// Swallow everything, like a machine that lost its power.
			io.Copy(io.Discard, src)
			return
		}
		time.Sleep(rate)
		if _, err := dst.Write(buf[:n]); err != nil {
			return
		}
	}
}

func (b *badLink) set(change func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	change()
}

func TestSFTPTarget(t *testing.T) {
	s := startSSH(t)
	ctx := context.Background()
	for _, how := range []string{"password", "prompt", "key"} {
		root := filepath.Join(t.TempDir(), "backups")
		cfg := s.config(root)
		switch how {
		case "prompt":
			s.set(func() { s.prompt = true })
		case "key":
			signer, pemKey := newKey(t)
			s.set(func() { s.userKey = signer.PublicKey() })
			cfg.Password, cfg.PrivateKey = "", pemKey
		}
		if err := cfg.Validate(); err != nil {
			t.Fatal(err)
		}
		tg := newSFTP(cfg)
		defer tg.Close()
		if err := tg.Put(ctx, testFile, localFile(t, 10)); errCode(err) != codeNotMounted {
			t.Fatalf("%s: the folder isn't there, so nothing may be made: %v", how, err)
		}
		if err := tg.prepare(ctx); err != nil {
			t.Fatal(err)
		}
		targetRoundTrip(t, tg, 5<<20)
		if ents, _ := os.ReadDir(filepath.Join(root, "apps")); len(ents) != 0 {
			t.Errorf("empty run folder left behind")
		}
	}
	got, err := ScanHostKey(ctx, "127.0.0.1", s.addr.Port)
	if err != nil || got.Key != s.config("x").HostKey || !strings.HasPrefix(got.Fingerprint, "SHA256:") {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestSFTPRefusals(t *testing.T) {
	s := startSSH(t)
	ctx := context.Background()
	root := t.TempDir()
	try := func(what, code, text string, change func(*SFTPConfig)) {
		t.Helper()
		cfg := s.config(root)
		change(&cfg)
		tg := newSFTP(cfg)
		defer tg.Close()
		err := tg.Put(ctx, testFile, localFile(t, 10))
		if errCode(err) != code || !strings.Contains(err.Error(), text) || strings.Contains(err.Error(), "secret-pw") {
			t.Errorf("%s: %q %v", what, errCode(err), err)
		}
	}
	try("wrong password", codeDenied, "refused the user", func(c *SFTPConfig) { c.Password = "secret-pw" })
	try("no host key", codeHostKey, "never confirmed", func(c *SFTPConfig) { c.HostKey = "" })
	other, _ := newKey(t)
	try("another host key", codeHostKey, "changed", func(c *SFTPConfig) { c.HostKey = hostKeyOf(other.PublicKey()).Key })
	try("nobody listens", codeUnreachable, "can't reach", func(c *SFTPConfig) { c.Port = 1 })
	s.set(func() { s.readOnly = true })
	try("read-only", codeDenied, "may not", func(*SFTPConfig) {})
	s.set(func() { s.readOnly, s.noSFTP = false, true })
	try("no SFTP", codeDenied, "offers no SFTP", func(*SFTPConfig) {})
}

func TestSFTPBadConnection(t *testing.T) {
	t.Parallel()
	s := startSSH(t)
	link := startLink(t, s.addr.String())
	ctx := context.Background()
	root := t.TempDir()
	cfg := s.config(root)
	cfg.Port = link.port
	tg := newSFTP(cfg)
	tg.stall = 3 * time.Second // the disk may be busy with other tests
	defer tg.Close()
	src := localFile(t, 6<<20)

	link.set(func() { link.cut = 3 << 20 })
	if err := tg.Put(ctx, testFile, src); errCode(err) != codeUnreachable {
		t.Fatalf("cut halfway: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, testFile)); err == nil {
		t.Fatal("half a file under the real name")
	}
	// Slow is fine, as long as something moves: 6 MB take longer than the
	// time limit.
	link.set(func() { link.rate = 25 * time.Millisecond })
	start := time.Now()
	if err := tg.Put(ctx, testFile, src); err != nil {
		t.Fatalf("slow: %v", err)
	}
	if time.Since(start) < tg.stall {
		t.Logf("not slow enough to prove much: %s", time.Since(start))
	}
	link.set(func() { link.rate, link.cut = 0, 3<<20 })
	rc, err := tg.Open(ctx, testFile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, rc); err == nil {
		t.Fatal("a cut download read as whole")
	}
	rc.Close()

	if _, err := tg.List(ctx); err != nil {
		t.Fatalf("a new connection after a broken one: %v", err)
	}
	link.set(func() { link.hang = true })
	start = time.Now()
	if err := tg.Put(ctx, testFile, src); !errors.Is(err, errStalled) || errCode(err) != codeUnreachable || time.Since(start) > 15*time.Second {
		t.Fatalf("hanging, after %s: %v", time.Since(start), err)
	}
	c, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if _, err := tg.List(c); err == nil {
		t.Fatal("listed through a dead link")
	}
	link.set(func() { link.hang = false })
	if objs, err := tg.List(ctx); err != nil || len(objs) != 1 {
		t.Fatalf("back again: %v %v", objs, err)
	}
}

// The client reads a small file as a whole before the server has any of it:
// what counts as progress is what the server confirms.
func TestSFTPSlowEnd(t *testing.T) {
	t.Parallel()
	s := startSSH(t)
	link := startLink(t, s.addr.String())
	cfg := s.config(t.TempDir())
	cfg.Port = link.port
	tg := newSFTP(cfg)
	tg.stall = 3 * time.Second
	defer tg.Close()
	if err := tg.prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	link.set(func() { link.rate = 200 * time.Millisecond })
	start := time.Now()
	if err := tg.Put(context.Background(), testFile, localFile(t, 1<<20)); err != nil {
		t.Fatalf("after %s: %v", time.Since(start), err)
	}
	if time.Since(start) < tg.stall*3/2 {
		t.Fatalf("not slow enough to prove anything: %s", time.Since(start))
	}
}

func TestSFTPConfig(t *testing.T) {
	_, key := newKey(t)
	ok := SFTPConfig{Host: "nas.example.com", Port: 22, User: "u", Password: "p", Path: "backups/passify"}
	for name, change := range map[string]func(*SFTPConfig){
		"host":    func(c *SFTPConfig) { c.Host = "sftp://nas" },
		"port":    func(c *SFTPConfig) { c.Port = 70000 },
		"user":    func(c *SFTPConfig) { c.User = "" },
		"auth":    func(c *SFTPConfig) { c.Password = "" },
		"path":    func(c *SFTPConfig) { c.Path = "../x" },
		"root":    func(c *SFTPConfig) { c.Path = "/" },
		"key":     func(c *SFTPConfig) { c.PrivateKey = "rubbish" },
		"hostKey": func(c *SFTPConfig) { c.HostKey = "rubbish" },
	} {
		c := ok
		change(&c)
		if c.Validate() == nil {
			t.Errorf("%s: accepted %+v", name, c)
		}
	}
	ok.PrivateKey = "\n" + strings.TrimSpace(key) + "  "
	if err := ok.Validate(); err != nil {
		t.Error(err)
	}
}

// A saved password and host key stay with the server they were given for.
func TestSFTPSecretsStayWithTheirServer(t *testing.T) {
	old := Location{Type: TypeSFTP, SFTP: &SFTPConfig{Host: "nas.example.com", Port: 22, User: "u", Password: "saved", Path: "b"}}
	same := Location{Type: TypeSFTP, SFTP: &SFTPConfig{Host: "nas.example.com", User: "u", Path: "c"}}
	if err := same.prepare(&old); err != nil || same.SFTP.Password != "saved" {
		t.Errorf("the same server: %v %+v", err, same.SFTP)
	}
	for name, c := range map[string]SFTPConfig{
		"host": {Host: "other.example.com", User: "u", Path: "b"},
		"port": {Host: "nas.example.com", Port: 2222, User: "u", Path: "b"},
		"user": {Host: "nas.example.com", User: "v", Path: "b"},
	} {
		l := Location{Type: TypeSFTP, SFTP: &c}
		if err := l.prepare(&old); err == nil || l.SFTP.Password != "" {
			t.Errorf("another %s got the password: %v", name, err)
		}
	}
}
