import type { Connection, ConnectionProvider } from "../../types"

// The bootstrap-icons glyph of each provider that has one; any other
// provider, and every API key, gets a generic one.
const providerIcons: Record<string, string> = {
	dropbox: "bi-dropbox",
	google: "bi-google",
}

export function connectionIcon(kind: "key" | "oauth", provider: string) {
	if (kind === "key") return "bi-key"
	return providerIcons[provider] ?? "bi-plug"
}

// credentialLabel says what a connection holds: "API key", or the provider
// and the account it granted.
export function credentialLabel(
	providers: ConnectionProvider[],
	c: Connection,
): string {
	if (c.kind === "key") return "API key"
	const name = providers.find((p) => p.id === c.provider)?.name ?? c.provider
	return c.account ? `${name} · ${c.account}` : name
}

// sharedAccount lists the other OAuth connections granted by the same
// provider account as `c`. Two titles on one account can be on purpose, so
// it is a warning, never a refusal — but when a workspace holds yours and a
// partner's accounts, it usually means a consent granted the wrong one.
export function sharedAccount(
	connections: Connection[],
	c: Connection,
): Connection[] {
	if (c.kind !== "oauth" || !c.account) return []
	const account = c.account.toLowerCase()
	return connections.filter(
		(o) =>
			o.id !== c.id &&
			o.kind === "oauth" &&
			o.provider === c.provider &&
			o.account.toLowerCase() === account,
	)
}

// SharedAccount warns, under a connection's account, that other connections
// were granted by the same account.
export function SharedAccount({ others }: { others: Connection[] }) {
	if (others.length === 0) return null
	return (
		<div class="text-warning-emphasis">
			<i class="bi bi-exclamation-triangle" /> Same account as{" "}
			{others.map((o) => `“${o.title}”`).join(", ")}
		</div>
	)
}
