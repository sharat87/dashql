package server

// Signup allowlist.
//
// This is the single, obvious place the signup restriction lives. Only the
// email below may create an account, so the app is safe to publish without
// an open signup. To open signup to everyone, just delete this function —
// nothing else references it.
func isAllowedEmail(email string) bool {
	return email == "shrikantsharat.k@gmail.com"
}
