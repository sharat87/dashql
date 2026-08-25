//go:build !dev

package server

// Signup allowlist (production build — the `dev` tag absent, matching
// `scripts/serve.sh` which only enables it with `-tags dev`).
//
// This is the single, obvious place the signup restriction lives. Only the
// email below may create an account, so the app is safe to publish without
// an open signup. To open signup to everyone, just delete this function —
// nothing else references it. To add a dev user when building with `-tags
// dev`, see allowlist_dev.go.
func isAllowedEmail(email string) bool {
	return email == "shrikantsharat.k@gmail.com"
}

// isDevVerifiedEmail reports whether a signup may skip email verification.
// Nobody may in production; the dev build exempts its throwaway account, see
// allowlist_dev.go.
func isDevVerifiedEmail(email string) bool {
	return false
}
