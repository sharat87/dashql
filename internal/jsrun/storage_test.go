package jsrun

import (
	"context"
	"strings"
	"testing"
)

// fakeStorage is a minimal StorageProvider for tests, backed by a map.
type fakeStorage struct {
	m map[string]any
}

func (f *fakeStorage) Get(_ context.Context, name string) (any, error) {
	return f.m[name], nil
}

func (f *fakeStorage) Set(_ context.Context, values map[string]any) error {
	for k, v := range values {
		if v == nil {
			delete(f.m, k)
			continue
		}
		f.m[k] = v
	}
	return nil
}

func TestStorageSetGet(t *testing.T) {
	store := &fakeStorage{m: map[string]any{}}
	o := testOpts()
	o.Storage = store
	r := Run(context.Background(), `
		await $storage.set({ count: 7, note: "hi", flag: true, nested: { a: [1, 2] } })
		console.log(await $storage.get("count"))
		console.log(await $storage.get("note"))
		console.log((await $storage.get("nested")).a[1])
		console.log(await $storage.get("missing"))
	`, o)
	if r.Err != nil {
		t.Fatalf("unexpected error: %v\nlog:\n%s", r.Err, r.Log)
	}
	want := "7\nhi\n2\nnull\n"
	if r.Log != want {
		t.Fatalf("log = %q, want %q", r.Log, want)
	}
}

func TestStorageNullClears(t *testing.T) {
	store := &fakeStorage{m: map[string]any{"gone": "x", "kept": "y"}}
	o := testOpts()
	o.Storage = store
	r := Run(context.Background(), `
		await $storage.set({ gone: null })   // clears
		await $storage.set({ new: 1 })       // untouched keys stay
		console.log(await $storage.get("gone"))
		console.log(await $storage.get("kept"))
		console.log(await $storage.get("new"))
	`, o)
	if r.Err != nil {
		t.Fatalf("unexpected error: %v\nlog:\n%s", r.Err, r.Log)
	}
	if r.Log != "null\ny\n1\n" {
		t.Fatalf("log = %q", r.Log)
	}
}

func TestStorageAbsentWhenNoProvider(t *testing.T) {
	r := Run(context.Background(), `
		console.log(typeof $storage)
		try { await $storage.set({a:1}) } catch (e) { console.log(e.message) }
	`, testOpts())
	if r.Err != nil {
		t.Fatalf("unexpected error: %v\nlog:\n%s", r.Err, r.Log)
	}
	// The object is always installed (so typeof reports it), but a nil
	// provider makes set/get throw rather than silently no-op.
	if r.Log != "object\nstorage is not available here\n" {
		t.Fatalf("log = %q", r.Log)
	}
}

func TestStorageBadCallShapes(t *testing.T) {
	store := &fakeStorage{m: map[string]any{}}
	o := testOpts()
	o.Storage = store

	cases := []struct {
		code string
		want string
	}{
		{`await $storage.set(["a", "b"])`, "must be an object"},
		{`await $storage.set()`, "one object"},
		{`await $storage.get()`, "non-empty string"},
		{`await $storage.get("")`, "non-empty string"},
	}
	for _, c := range cases {
		r := Run(context.Background(), `
			try { `+c.code+`; console.log("no-throw") }
			catch (e) { console.log(e.message) }
		`, o)
		if r.Err != nil {
			t.Fatalf("%q: unexpected error: %v", c.code, r.Err)
		}
		if !strings.Contains(r.Log, c.want) {
			t.Fatalf("%q: log = %q, want substring %q", c.code, r.Log, c.want)
		}
	}
}

func TestStorageSetRejectsFunctionValue(t *testing.T) {
	store := &fakeStorage{m: map[string]any{}}
	o := testOpts()
	o.Storage = store
	r := Run(context.Background(), `
		try { await $storage.set({ f: function () {} }); console.log("no-throw") }
		catch (e) { console.log(e.message) }
	`, o)
	if r.Err != nil {
		t.Fatalf("unexpected error: %v", r.Err)
	}
	if !strings.Contains(r.Log, "not JSON") {
		t.Fatalf("log = %q, want not-JSON", r.Log)
	}
}
