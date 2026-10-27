import { createContext } from "preact"
import { useContext } from "preact/hooks"
import type { Me } from "../../types"

// The signed-in session (GET /api/auth/me) for the pages inside the app
// shell, which provides it, so a component deep in a page (the agent's chat)
// can tell the user's own messages and threads from a teammate's.
export const MeContext = createContext<Me | null>(null)

export function useMe(): Me {
	const me = useContext(MeContext)
	if (!me) throw new Error("useMe outside the signed-in shell")
	return me
}

// memberLabel names a member by email, or "you" for the signed-in user;
// null when there is no one to name (an account since deleted).
export function memberLabel(
	email: string | null | undefined,
	me: Me,
): string | null {
	if (!email) return null
	return email === me.user.email ? "you" : email
}
