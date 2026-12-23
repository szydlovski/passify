package mesh

import (
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"passify/internal/tcpfwd"
)

// Ports of a service address that a container publishes on this whole
// server too (the proxy has 80 and 443). Docker's rules would send a call
// to such a port to that container, and its listener keeps the relay from
// taking the port. The relay then listens on another port, and a rule ahead
// of Docker's brings the calls there.

// RedirectChain is the nat chain with those rules.
const RedirectChain = "PASSIFY-RELAY"

type redirects struct {
	mu      sync.Mutex
	applied string
	warned  time.Time
}

// RedirectRules is the chain's content in iptables-restore form, "" when
// there are no relays.
func RedirectRules(sts []tcpfwd.Status) string {
	var hosts []string
	var b strings.Builder
	fmt.Fprintf(&b, "*nat\n:%s - [0:0]\n", RedirectChain)
	for _, s := range sts {
		if !validV4(s.Host) || !s.Listening {
			continue
		}
		hosts = append(hosts, s.Host)
		if s.Actual != 0 {
			fmt.Fprintf(&b, "-A %s -d %s/32 -p tcp --dport %d -j DNAT --to-destination %s:%d\n", RedirectChain, s.Host, s.Port, s.Host, s.Actual)
		}
	}
	if len(hosts) == 0 {
		return ""
	}
	for _, h := range sortedUnique(hosts) {
		// Past Docker's rules for published ports.
		fmt.Fprintf(&b, "-A %s -d %s/32 -j ACCEPT\n", RedirectChain, h)
	}
	b.WriteString("COMMIT\n")
	return b.String()
}

func (r *Relays) syncRedirects() {
	r.nat.mu.Lock()
	defer r.nat.mu.Unlock()
	sts := r.fwd.Statuses()
	slices.SortFunc(sts, func(a, b tcpfwd.Status) int {
		return strings.Compare(fmt.Sprint(a.Host, " ", a.Port), fmt.Sprint(b.Host, " ", b.Port))
	})
	rules := RedirectRules(sts)
	if rules == "" && r.nat.applied == "" {
		return
	}
	if rules == "" {
		rules = "*nat\n:" + RedirectChain + " - [0:0]\nCOMMIT\n"
	}
	if _, err := exec.LookPath("iptables-restore"); err != nil {
		return // said once by the firewall
	}
	if rules == r.nat.applied && natJump("PREROUTING", "-C") == nil {
		return
	}
	err := restoreRules(rules)
	for _, chain := range []string{"PREROUTING", "OUTPUT"} {
		if err == nil && natJump(chain, "-C") != nil {
			err = natJump(chain, "-I")
		}
	}
	if err != nil {
		r.nat.applied = ""
		if time.Since(r.nat.warned) > 10*time.Minute {
			r.nat.warned = time.Now()
			r.log().Warn("mesh: calls to ports this server publishes itself (80, 443) don't reach services here", "err", err)
		}
		return
	}
	r.nat.applied = rules
}

func natJump(chain, op string) error {
	out, err := exec.Command("iptables", "-t", "nat", op, chain, "-j", RedirectChain).CombinedOutput()
	if err != nil {
		return fmt.Errorf("jump to %s: %w: %s", RedirectChain, err, strings.TrimSpace(string(out)))
	}
	return nil
}
