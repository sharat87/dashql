// Compact, local-time formatting for timestamps in lists and run logs.

// formatDateTime renders an ISO timestamp as e.g. "25 Aug 19:00" (this year)
// or "25 Aug 2025 19:00" (another year) in the browser's local zone.
export function formatDateTime(iso: string): string {
	const d = new Date(iso)
	const sameYear = d.getFullYear() === new Date().getFullYear()
	return d.toLocaleString(undefined, {
		day: "numeric",
		month: "short",
		year: sameYear ? undefined : "numeric",
		hour: "2-digit",
		minute: "2-digit",
		hour12: false,
	})
}

// relativeTime renders the distance from now: "in 3h", "2m ago", "just now".
export function relativeTime(iso: string): string {
	const diff = new Date(iso).getTime() - Date.now()
	const abs = Math.abs(diff)
	let text: string
	if (abs < 45_000) return "just now"
	if (abs < 3_600_000) text = `${Math.round(abs / 60_000)}m`
	else if (abs < 86_400_000) text = `${Math.round(abs / 3_600_000)}h`
	else text = `${Math.round(abs / 86_400_000)}d`
	return diff > 0 ? `in ${text}` : `${text} ago`
}

// formatDuration renders milliseconds as "12ms", "1.4s", "2m 5s".
export function formatDuration(ms: number): string {
	if (ms < 1000) return `${ms}ms`
	if (ms < 60_000) return `${(ms / 1000).toFixed(1)}s`
	const m = Math.floor(ms / 60_000)
	const s = Math.round((ms % 60_000) / 1000)
	return `${m}m ${s}s`
}

// localTimeZoneAbbr returns a short code for the viewer's local timezone —
// "IST", "EDT", "GMT+8" — used to label timestamptz columns once in their
// header, since the cells beneath are rendered in that zone.
//
// The platform's own timezone database answers this, so there is nothing here
// to keep up to date. The locale is deliberately left as the viewer's default
// rather than pinned: a short zone name only exists in the locales that
// actually use it, so `en-US` names America/New_York "EDT" but calls
// Asia/Kolkata "GMT+5:30", and `en-IN` does the reverse. Since the zone being
// named is always the viewer's *own*, their own locale is the one most likely
// to have a name for it; anywhere it doesn't, Intl falls back to a GMT offset,
// which is exactly the fallback we want anyway.
export function localTimeZoneAbbr(): string {
	try {
		const parts = new Intl.DateTimeFormat(undefined, {
			timeZoneName: "short",
		}).formatToParts(new Date())
		const name = parts.find((p) => p.type === "timeZoneName")?.value
		if (name) return name
	} catch {
		/* ignore; fall through to the offset below */
	}
	// Intl unavailable or nameless: build the offset code by hand.
	const east = -new Date().getTimezoneOffset() // minutes east of UTC now
	const sign = east >= 0 ? "+" : "-"
	const abs = Math.abs(east)
	const hh = Math.floor(abs / 60)
	const mm = abs % 60
	return `GMT${sign}${hh}${mm ? `:${String(mm).padStart(2, "0")}` : ""}`
}
