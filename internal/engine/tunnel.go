package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

const (
	TunnelName        = "passify-cloudflared"
	CloudflaredImage  = "cloudflare/cloudflared:latest"
	labelTunnelDigest = "dev.passify.tunnel"
)

// TunnelOrigin is where cloudflared sends traffic: Caddy's HTTP port.
func (e *Engine) TunnelOrigin() string {
	return fmt.Sprintf("http://%s:%d", CaddyName, e.cfg.HTTPPort)
}

// SyncTunnelAgent runs cloudflared when a tunnel is set up and removes it
// when not. It is a system container, like Caddy, shown on the Server page.
func (e *Engine) SyncTunnelAgent(ctx context.Context) error {
	token := ""
	if e.cfg.DNS != nil {
		t, err := e.cfg.DNS.TunnelToken(ctx)
		if err != nil {
			return err
		}
		token = t
	}
	sum := sha256.Sum256([]byte(token))
	digest := hex.EncodeToString(sum[:8])
	cur, err := e.docker.ContainerInspect(ctx, TunnelName, client.ContainerInspectOptions{})
	exists := err == nil
	if exists && (token == "" || cur.Container.Config.Labels[labelTunnelDigest] != digest) {
		if _, err := e.docker.ContainerRemove(ctx, TunnelName, client.ContainerRemoveOptions{Force: true}); err != nil {
			return fmt.Errorf("remove cloudflared: %w", err)
		}
		exists = false
	}
	if token == "" {
		return nil
	}
	if exists {
		if !cur.Container.State.Running {
			_, err := e.docker.ContainerStart(ctx, TunnelName, client.ContainerStartOptions{})
			return err
		}
		return nil
	}
	if err := e.pull(ctx, CloudflaredImage, io.Discard); err != nil && !e.imageExists(ctx, CloudflaredImage) {
		return err
	}
	res, err := e.docker.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: TunnelName,
		Config: &container.Config{
			Image:  CloudflaredImage,
			Cmd:    []string{"tunnel", "--no-autoupdate", "run"},
			Env:    []string{"TUNNEL_TOKEN=" + token},
			Labels: map[string]string{LabelManaged: "true", LabelKind: "tunnel", labelTunnelDigest: digest},
		},
		HostConfig: &container.HostConfig{
			RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyUnlessStopped},
			LogConfig:     logConfig(),
		},
		NetworkingConfig: &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{EdgeNetwork: {}}},
	})
	if err != nil {
		return fmt.Errorf("create cloudflared: %w", err)
	}
	if _, err := e.docker.ContainerStart(ctx, res.ID, client.ContainerStartOptions{}); err != nil {
		return fmt.Errorf("start cloudflared: %w", err)
	}
	return nil
}
