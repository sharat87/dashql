// What to show for a caught value: its message when it is an Error, else
// the fallback naming what failed.
export function errorMessage(err: unknown, fallback: string): string {
	return err instanceof Error ? err.message : fallback
}
