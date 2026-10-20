//go:build dev

package server

// The dev build's throwaway account (`-tags dev`, as `scripts/serve.sh` uses
// via `go run -tags dev ./cmd/server`), so an agent or a second developer
// can log into a local instance without the owner's credentials. The same
// tag guards staticfs_dev.go, so the two are always in step.
//
// isDevVerifiedEmail reports whether a signup may skip email verification.
// No mail can ever be delivered to a .local address, so dev@dashql.local is
// created already-verified and no verification email is sent. The
// production version (dev_account.go) never exempts anyone.
func isDevVerifiedEmail(email string) bool {
	return email == "dev@dashql.local"
}
