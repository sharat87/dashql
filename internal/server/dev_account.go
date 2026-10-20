//go:build !dev

package server

// isDevVerifiedEmail reports whether a signup may skip email verification.
// Nobody may in production; the dev build exempts its throwaway account, see
// dev_account_dev.go.
func isDevVerifiedEmail(email string) bool {
	return false
}
