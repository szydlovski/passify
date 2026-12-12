//go:build !linux

package mesh

import (
	"errors"
	"log/slog"

	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

// Link is Linux only.
type Link struct{}

func Up(wgtypes.Key, *slog.Logger) (*Link, error) {
	return nil, errors.New("the server mesh needs Linux")
}
func (l *Link) Mode() string                 { return "" }
func (l *Link) PublicKey() string            { return "" }
func (l *Link) Close()                       {}
func (l *Link) Remove()                      {}
func (l *Link) Apply(Node) error             { return errors.New("the server mesh needs Linux") }
func (l *Link) Handshakes() map[string]int64 { return nil }
