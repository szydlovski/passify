package alert

import (
	"context"
	"fmt"
	"time"
)

// DiskUsage reports free and total bytes of the filesystem at path.
type DiskUsage func(path string) (free, total uint64, err error)

// WatchDisk checks the filesystems holding paths every interval and
// alerts once when free space drops under the configured percentage, and
// once more when it recovers.
func (n *Notifier) WatchDisk(ctx context.Context, paths func(context.Context) []string, usage DiskUsage, interval time.Duration) {
	low := map[string]bool{}
	check := func() {
		cfg, err := n.Config(ctx)
		if err != nil || cfg.DiskFreePercent <= 0 {
			return
		}
		for _, p := range paths(ctx) {
			free, total, err := usage(p)
			if err != nil || total == 0 {
				continue
			}
			pct := float64(free) * 100 / float64(total)
			switch {
			case pct < float64(cfg.DiskFreePercent) && !low[p]:
				low[p] = true
				_ = n.Send(ctx, Alert{Kind: "disk_low", Severity: "critical",
					Title:   fmt.Sprintf("Disk almost full: %.0f%% free", pct),
					Message: fmt.Sprintf("%s has %s free of %s. Deploys, builds and backups fail when it fills up. Clean up images on the Server page, or add space.", p, human(free), human(total)),
				}, "", 0)
			case pct >= float64(cfg.DiskFreePercent)+5 && low[p]:
				low[p] = false
				_ = n.Send(ctx, Alert{Kind: "disk_ok", Severity: "info",
					Title:   fmt.Sprintf("Disk space recovered: %.0f%% free", pct),
					Message: fmt.Sprintf("%s has %s free of %s.", p, human(free), human(total)),
				}, "", 0)
			}
		}
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	check()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			check()
		}
	}
}

func human(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := uint64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}
