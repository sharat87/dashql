import { useCallback, useEffect, useRef, useState } from "preact/hooks"
import { CHANGED_EVENT } from "./api"
import { errorMessage } from "./errors"

interface LoadState<T> {
	// The key this state was loaded for.
	key: string | number
	// What the last fetch that worked answered; null until one has.
	data: T | null
	// False only while the first fetch is out.
	loaded: boolean
	// Why the first fetch failed: there is nothing to show.
	error: string
	// Why a later fetch failed: `data` is what was last loaded, and the page
	// says so instead of passing it off as current.
	stale: string
	// Counts fetches that worked, so a page can react to each one.
	loads: number
}

// useLoad is the one loader a page shows its server data through: the first
// load and every refresh run the same `fetcher`. It refetches whenever the
// app announces a change (CHANGED_EVENT — an agent turn's end, a save) and
// whenever the page calls `reload` (a poll). `key` names what is being
// loaded (an entity's id): when it changes, everything starts over. A null
// fetcher loads nothing (a create page) and counts as loaded.
//
// A reload asked for while a fetch is out runs once that one lands, so a slow
// answer is never thrown away for a newer question — and never applied over
// a newer answer either.
export function useLoad<T>(
	fetcher: (() => Promise<T>) | null,
	fallback: string,
	key: string | number = "",
) {
	const fetcherRef = useRef(fetcher)
	fetcherRef.current = fetcher
	const [loadedState, setState] = useState<LoadState<T>>(() =>
		emptyState(key, fetcher === null),
	)
	// On the render a new key arrives, the old key's data is not this one's.
	const state =
		loadedState.key === key ? loadedState : emptyState<T>(key, fetcher === null)
	const flight = useRef({ busy: false, again: false })

	const reload = useCallback(() => {
		const f = flight.current
		const fetch = fetcherRef.current
		if (!fetch) return
		if (f.busy) {
			f.again = true
			return
		}
		f.busy = true
		fetch()
			.then(
				(data) => {
					if (f !== flight.current) return
					setState((s) => ({
						key: s.key,
						data,
						loaded: true,
						error: "",
						stale: "",
						loads: s.loads + 1,
					}))
				},
				(err: unknown) => {
					if (f !== flight.current) return
					setState((s) =>
						s.data === null
							? { ...s, loaded: true, error: errorMessage(err, fallback) }
							: {
									...s,
									stale: `Couldn't refresh this page (${errorMessage(err, "the request failed")}). It may be out of date.`,
								},
					)
				},
			)
			.then(() => {
				if (f !== flight.current) return
				f.busy = false
				if (f.again) {
					f.again = false
					reload()
				}
			})
	}, [])

	useEffect(() => {
		// A new key abandons whatever fetch is out for the old one.
		flight.current = { busy: false, again: false }
		setState(emptyState(key, fetcherRef.current === null))
		reload()
		return () => {
			flight.current = { busy: false, again: false }
		}
	}, [key])

	useEffect(() => {
		window.addEventListener(CHANGED_EVENT, reload)
		return () => window.removeEventListener(CHANGED_EVENT, reload)
	}, [])

	// setData patches what is shown with something the page already knows (a
	// run it just started, a key it just regenerated) without a refetch.
	const setData = useCallback((patch: (prev: T) => T) => {
		setState((s) => (s.data === null ? s : { ...s, data: patch(s.data) }))
	}, [])

	return { ...state, reload, setData }
}

function emptyState<T>(key: string | number, loaded: boolean): LoadState<T> {
	return { key, data: null, loaded, error: "", stale: "", loads: 0 }
}
