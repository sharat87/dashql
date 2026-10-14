import { useState } from "preact/hooks"
import { logout } from "./api"

// useLogout is a Logout button's handler and its busy flag. The user is
// logged out client-side even if the request failed — an already-dead
// session shouldn't strand them on the page.
export function useLogout(onLoggedOut: () => void): [boolean, () => void] {
	const [loggingOut, setLoggingOut] = useState(false)
	return [
		loggingOut,
		() => {
			setLoggingOut(true)
			logout().finally(onLoggedOut)
		},
	]
}
