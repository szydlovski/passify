package api

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"passify/internal/changelog"
	"passify/internal/spec"
	"passify/internal/store"
)

// refuseOlder stops the installation of a version older than the running one
// until the person says yes. An older version ignores settings it doesn't
// know, and for some of them that means a site that was closed is open.
func (s *Server) refuseOlder(ctx context.Context, ver string) error {
	if !changelog.Newer(s.version, ver) {
		return nil
	}
	msg := fmt.Sprintf("%s is older than %s, which runs now. It ignores settings it doesn't know", ver, s.version)
	lost, err := s.lostSettings(ctx, ver)
	switch {
	case err != nil:
		return err
	case len(lost) > 0:
		msg += ". " + strings.Join(lost, ". ") + ". Saving one of these services there removes its settings for good"
	}
	return errf(409, "older_version", "to install it anyway, add older=1 (passify update --older)", "%s", msg)
}

// lostSettings says what an older version would do differently here, the
// domains that would stand open first.
func (s *Server) lostSettings(ctx context.Context, ver string) ([]string, error) {
	if !changelog.Newer("2.0.0", ver) {
		return nil, nil
	}
	services, err := s.st.Services(ctx, store.ServiceFilter{})
	if err != nil {
		return nil, err
	}
	var open, redirects, buckets []string
	add := func(to *[]string, name string) {
		if !slices.Contains(*to, name) {
			*to = append(*to, name)
		}
	}
	for _, v := range services {
		// What is saved, and what runs until the next deploy.
		for _, rev := range slices.Compact([]int{v.Revision, v.DeployedRevision}) {
			if rev == 0 {
				continue
			}
			sp, err := s.st.Spec(ctx, v.ID, rev)
			if err != nil {
				return nil, err
			}
			for _, d := range sp.Domains {
				name := d.Host
				if d.Platform() {
					name = "the generated address of " + target(v)
				}
				if (d.Access != "" && d.Access != spec.AccessPublic) || len(d.Allow) > 0 {
					add(&open, name)
				}
				if d.Redirect != nil {
					add(&redirects, name)
				}
			}
			if sp.Bucket != nil && sp.Bucket.Shared {
				add(&buckets, target(v))
			}
		}
	}
	var out []string
	if len(open) > 0 {
		out = append(out, "Open to everyone, without their password, sign-in or address list: "+strings.Join(open, ", "))
	}
	if len(redirects) > 0 {
		out = append(out, "No longer redirected: "+strings.Join(redirects, ", "))
	}
	if len(buckets) > 0 {
		out = append(out, "Shared buckets that can't be deployed: "+strings.Join(buckets, ", "))
	}
	return out, nil
}
