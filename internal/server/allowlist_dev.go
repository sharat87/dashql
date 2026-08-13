//go:build dev

package server

// Signup allowlist for local dev builds (`-tags dev`, as `scripts/serve.sh`
// uses via `go run -tags dev ./cmd/server`). It deliberately lets a second,
// throwaway dev email create an account so an agent or second developer can
// log into a local instance without ever touching the owner's credentials.
//
// This file is compiled only when the `dev` build tag is set; the production
// allowlist (owner-only) lives in allowlist.go. The same tag guards
// staticfs_dev.go, so the two are always in step.
//
// Like the production one, this is the single obvious place the dev signup
// restriction lives.
func isAllowedEmail(email string) bool {
	switch email {
	case "shrikantsharat.k@gmail.com", "dev@dashql.local":
		return true
	}
	return false
}
