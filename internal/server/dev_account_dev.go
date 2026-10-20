//go:build dev

package server

import "strings"

// The dev build's throwaway accounts (`-tags dev`, as `scripts/serve.sh`
// uses via `go run -tags dev ./cmd/server`), so an agent or a second
// developer can log into a local instance without the owner's credentials:
// dev@dashql.local, or a clean one like demo@dashql.local for screenshots.
// The same tag guards staticfs_dev.go, so the two are always in step.
//
// isDevVerifiedEmail reports whether a signup may skip email verification.
// No mail can ever be delivered to a @dashql.local address, so one is
// created already-verified and no verification email is sent. The
// production version (dev_account.go) never exempts anyone.
func isDevVerifiedEmail(email string) bool {
	return strings.HasSuffix(email, "@dashql.local")
}
