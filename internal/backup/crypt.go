// Package backup makes encrypted copies of Passify's state (the data
// directory) and of every Postgres database it runs, keeps a few on the
// server and sends them to S3-compatible storage off the server.
package backup

import (
	"bufio"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// Backups hold master.key and every database, so they are encrypted with a
// key of their own, kept in data/backup.key and never inside a backup. Lose
// the server and that key, and the backups can't be read: keep a copy of it
// somewhere else (a password manager).
//
// Format: magic, 7-byte random nonce prefix, then chunks of up to 1 MiB,
// each as a 4-byte ciphertext length and AES-256-GCM ciphertext. A chunk's
// nonce is prefix ‖ counter (4 bytes) ‖ last-chunk flag, so chunks can't be
// reordered, dropped or cut short without the reader noticing.

const (
	magic     = "PFYBAK1\n"
	keyPrefix = "pfybk1:"
	chunkSize = 1 << 20
	prefixLen = 7
)

// Key is a backup encryption key.
type Key [32]byte

// NewKey makes a random key.
func NewKey() (Key, error) {
	var k Key
	_, err := rand.Read(k[:])
	return k, err
}

// String is the key as people copy it: "pfybk1:…".
func (k Key) String() string { return keyPrefix + base64.RawURLEncoding.EncodeToString(k[:]) }

// ParseKey reads a key written by String.
func ParseKey(s string) (Key, error) {
	var k Key
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, keyPrefix) {
		return k, errors.New("not a Passify backup key (it starts with " + keyPrefix + ")")
	}
	b, err := base64.RawURLEncoding.DecodeString(s[len(keyPrefix):])
	if err != nil || len(b) != len(k) {
		return k, errors.New("the backup key is damaged")
	}
	copy(k[:], b)
	return k, nil
}

// LoadOrCreateKey reads the key at path, creating it (0600) on first use.
func LoadOrCreateKey(path string) (Key, error) {
	b, err := os.ReadFile(path)
	if err == nil {
		return ParseKey(string(b))
	}
	if !errors.Is(err, os.ErrNotExist) {
		return Key{}, err
	}
	k, err := NewKey()
	if err != nil {
		return k, err
	}
	return k, os.WriteFile(path, []byte(k.String()+"\n"), 0o600)
}

// LoadKey reads the key at path.
func LoadKey(path string) (Key, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Key{}, err
	}
	return ParseKey(string(b))
}

func (k Key) aead() cipher.AEAD {
	block, _ := aes.NewCipher(k[:])
	a, _ := cipher.NewGCM(block)
	return a
}

func nonce(prefix []byte, n uint32, last bool) []byte {
	out := make([]byte, 12)
	copy(out, prefix)
	binary.BigEndian.PutUint32(out[prefixLen:], n)
	if last {
		out[11] = 1
	}
	return out
}

type encWriter struct {
	w      io.Writer
	aead   cipher.AEAD
	prefix []byte
	header []byte
	buf    []byte
	n      uint32
	closed bool
}

// Encrypt returns a writer that encrypts into w. Close it to write the
// final chunk; without that the backup can't be read.
func Encrypt(w io.Writer, k Key) (io.WriteCloser, error) {
	prefix := make([]byte, prefixLen)
	if _, err := rand.Read(prefix); err != nil {
		return nil, err
	}
	header := append([]byte(magic), prefix...)
	if _, err := w.Write(header); err != nil {
		return nil, err
	}
	return &encWriter{w: w, aead: k.aead(), prefix: prefix, header: header, buf: make([]byte, 0, chunkSize)}, nil
}

func (e *encWriter) Write(p []byte) (int, error) {
	if e.closed {
		return 0, errors.New("backup: write after close")
	}
	total := len(p)
	for len(p) > 0 {
		n := min(chunkSize-len(e.buf), len(p))
		e.buf = append(e.buf, p[:n]...)
		p = p[n:]
		if len(e.buf) == chunkSize {
			if err := e.flush(false); err != nil {
				return 0, err
			}
		}
	}
	return total, nil
}

func (e *encWriter) flush(last bool) error {
	if e.n == ^uint32(0) {
		return errors.New("backup: too many chunks")
	}
	ct := e.aead.Seal(nil, nonce(e.prefix, e.n, last), e.buf, e.header)
	e.n++
	e.buf = e.buf[:0]
	var l [4]byte
	binary.BigEndian.PutUint32(l[:], uint32(len(ct)))
	if _, err := e.w.Write(l[:]); err != nil {
		return err
	}
	_, err := e.w.Write(ct)
	return err
}

func (e *encWriter) Close() error {
	if e.closed {
		return nil
	}
	e.closed = true
	return e.flush(true)
}

type decReader struct {
	r      *bufio.Reader
	aead   cipher.AEAD
	prefix []byte
	header []byte
	buf    []byte
	n      uint32
	done   bool
	err    error
}

// ErrNotBackup means the data isn't a Passify backup.
var ErrNotBackup = errors.New("not a Passify backup file")

// Decrypt returns a reader of the plaintext in r. It fails, rather than
// returning less, if the file was cut short or changed, or the key is wrong.
func Decrypt(r io.Reader, k Key) (io.Reader, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	header := make([]byte, len(magic)+prefixLen)
	if _, err := io.ReadFull(br, header); err != nil || string(header[:len(magic)]) != magic {
		return nil, ErrNotBackup
	}
	return &decReader{r: br, aead: k.aead(), prefix: header[len(magic):], header: header}, nil
}

func (d *decReader) Read(p []byte) (int, error) {
	for len(d.buf) == 0 {
		if d.err != nil {
			return 0, d.err
		}
		if d.done {
			// Anything after the last chunk is tampering.
			if _, err := d.r.ReadByte(); err == nil {
				d.err = errors.New("backup: data after the end")
				return 0, d.err
			}
			return 0, io.EOF
		}
		d.next()
	}
	n := copy(p, d.buf)
	d.buf = d.buf[n:]
	return n, nil
}

func (d *decReader) next() {
	var l [4]byte
	if _, err := io.ReadFull(d.r, l[:]); err != nil {
		d.err = errors.New("backup: the file is cut short")
		return
	}
	size := binary.BigEndian.Uint32(l[:])
	if size > chunkSize+uint32(d.aead.Overhead()) {
		d.err = errors.New("backup: damaged chunk")
		return
	}
	ct := make([]byte, size)
	if _, err := io.ReadFull(d.r, ct); err != nil {
		d.err = errors.New("backup: the file is cut short")
		return
	}
	// Try as a middle chunk, then as the last one.
	pt, err := d.aead.Open(nil, nonce(d.prefix, d.n, false), ct, d.header)
	if err != nil {
		pt, err = d.aead.Open(nil, nonce(d.prefix, d.n, true), ct, d.header)
		if err != nil {
			if d.n == 0 {
				d.err = errors.New("backup: wrong key, or the file is damaged")
			} else {
				d.err = fmt.Errorf("backup: chunk %d is damaged", d.n)
			}
			return
		}
		d.done = true
	}
	d.n++
	d.buf = pt
}
