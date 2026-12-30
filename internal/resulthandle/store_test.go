package resulthandle

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func newStore(t *testing.T, limits Limits) *Store {
	t.Helper()
	store, err := New(limits)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func testLimits() Limits {
	return Limits{MaxEntries: 8, MaxTotalBytes: 256, MaxValueBytes: 128, TTL: time.Minute}
}

func testScope() Scope { return Scope{Profile: "analysis", Principal: "caller-a"} }

func put(t *testing.T, store *Store, scope Scope, value json.RawMessage) Descriptor {
	t.Helper()
	descriptor, err := store.Put(scope, value)
	if err != nil {
		t.Fatal(err)
	}
	return descriptor
}

func TestDescriptorContainsOnlyOpaqueIDAndTypeMetadata(t *testing.T) {
	t.Parallel()
	store := newStore(t, testLimits())
	descriptor := put(t, store, testScope(), json.RawMessage(`{"secretKey":"secretValue"}`))

	id, err := base64.RawURLEncoding.DecodeString(descriptor.ID)
	if err != nil || len(id) != 24 {
		t.Fatal("handle ID is not an opaque 24-byte base64url identifier")
	}
	encoded, err := json.Marshal(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != `{"id":"`+descriptor.ID+`","type":"object","bytes":27}` {
		t.Fatalf("unexpected descriptor %s", encoded)
	}
}

func TestDescriptorReportsEachJSONRootType(t *testing.T) {
	t.Parallel()
	store := newStore(t, testLimits())
	for _, tc := range []struct{ value, want string }{
		{" \n [1,2]\t ", "array"},
		{`""`, "string"},
		{"0", "number"},
		{"-1.5e+5", "number"},
		{"true", "boolean"},
		{"false", "boolean"},
		{"null", "null"},
	} {
		got := put(t, store, testScope(), json.RawMessage(tc.value))
		if got.Type != tc.want {
			t.Errorf("value %q type = %q, want %q", tc.value, got.Type, tc.want)
		}
	}
}

func TestGetPreservesTheFullJSONAfterInputAndReadAreMutated(t *testing.T) {
	t.Parallel()
	store := newStore(t, testLimits())
	result := json.RawMessage(` {"x":[23,9007199254740993]} `)
	first := put(t, store, testScope(), result)
	second := put(t, store, testScope(), result)
	if second.ID == first.ID {
		t.Fatal("separate puts returned the same ID")
	}
	result[0] = '!'
	read, _, found := store.Get(testScope(), first.ID)
	if !found {
		t.Fatal("missing stored value")
	}
	read[1] = '!'

	got, _, found := store.Get(testScope(), first.ID)
	if !found || string(got) != ` {"x":[23,9007199254740993]} ` {
		t.Fatalf("Get returned (%s, %t)", got, found)
	}
}

func TestWrongPrincipalWrongProfileUnknownAndExpiredAreIndistinguishable(t *testing.T) {
	t.Parallel()
	store := newStore(t, testLimits())
	now := time.Unix(100, 0)
	store.now = func() time.Time { return now }
	saved := put(t, store, testScope(), json.RawMessage(`123`))
	for _, tc := range []struct {
		name  string
		scope Scope
		id    string
	}{
		{"other profile", Scope{Profile: "other", Principal: "caller-a"}, saved.ID},
		{"other principal", Scope{Profile: "analysis", Principal: "caller-b"}, saved.ID},
		{"unknown", testScope(), strings.Repeat("A", 32)},
	} {
		if value, _, ok := store.Get(tc.scope, tc.id); value != nil || ok {
			t.Errorf("%s returned (%s, %t), want (nil, false)", tc.name, value, ok)
		}
	}
	now = now.Add(59 * time.Second)
	if _, _, ok := store.Get(testScope(), saved.ID); !ok {
		t.Fatal("unexpired handle was missing")
	}
	now = now.Add(time.Second)
	if value, _, ok := store.Get(testScope(), saved.ID); value != nil || ok {
		t.Errorf("expired returned (%s, %t), want (nil, false)", value, ok)
	}
}

func TestPutValidatesBeforeUsingCapacity(t *testing.T) {
	t.Parallel()
	store := newStore(t, Limits{MaxEntries: 1, MaxTotalBytes: 5, MaxValueBytes: 5, TTL: time.Minute})
	for _, tc := range []struct {
		name  string
		scope Scope
		value json.RawMessage
		err   error
	}{
		{"no principal", Scope{Profile: "analysis"}, json.RawMessage(`true`), ErrInvalidScope},
		{"overlong profile", Scope{Profile: strings.Repeat("a", 257), Principal: "caller"}, json.RawMessage(`true`), ErrInvalidScope},
		{"malformed json", testScope(), json.RawMessage(`[,`), ErrInvalidValue},
		{"invalid utf8", testScope(), json.RawMessage{'"', 0xff, '"'}, ErrInvalidValue},
		{"value too large", testScope(), json.RawMessage(`123456`), ErrValueTooLarge},
	} {
		if _, err := store.Put(tc.scope, tc.value); !errors.Is(err, tc.err) {
			t.Errorf("%s: got %v, want %v", tc.name, err, tc.err)
		}
	}
	put(t, store, testScope(), json.RawMessage(`12345`))
}

func TestPutReclaimsExpiredEntriesBeforeCheckingCapacity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		limits Limits
	}{
		{"entry limit", Limits{MaxEntries: 1, MaxTotalBytes: 32, MaxValueBytes: 16, TTL: time.Minute}},
		{"byte limit", Limits{MaxEntries: 2, MaxTotalBytes: 6, MaxValueBytes: 6, TTL: time.Minute}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := newStore(t, tc.limits)
			now := time.Unix(100, 0)
			store.now = func() time.Time { return now }
			saved := put(t, store, testScope(), json.RawMessage(`1234`))
			if _, err := store.Put(testScope(), json.RawMessage(`5678`)); !errors.Is(err, ErrCapacity) {
				t.Fatalf("got %v, want ErrCapacity", err)
			}
			if _, _, ok := store.Get(testScope(), saved.ID); !ok {
				t.Fatal("capacity rejection evicted the live result")
			}
			now = now.Add(time.Minute)
			put(t, store, testScope(), json.RawMessage(`5678`))
		})
	}
}

func TestConcurrentPutsDoNotExceedCapacity(t *testing.T) {
	t.Parallel()
	store := newStore(t, Limits{MaxEntries: 4, MaxTotalBytes: 32, MaxValueBytes: 8, TTL: time.Minute})
	const attempts = 24
	added := make(chan string, attempts)
	var workers sync.WaitGroup
	for range attempts {
		workers.Go(func() {
			id, err := store.Put(testScope(), json.RawMessage(`"one"`))
			if errors.Is(err, ErrCapacity) {
				return
			}
			if err != nil {
				t.Errorf("unexpected put error: %v", err)
				return
			}
			added <- id.ID
			if got, _, ok := store.Get(testScope(), id.ID); !ok || string(got) != `"one"` {
				t.Errorf("Get returned (%s, %t)", got, ok)
			}
		})
	}
	workers.Wait()
	close(added)
	if len(added) != 4 {
		t.Fatalf("stored %d results, want 4", len(added))
	}
}

func TestNewRejectsInvalidLimits(t *testing.T) {
	t.Parallel()
	for _, limits := range []Limits{
		{MaxEntries: 0, MaxTotalBytes: 64, MaxValueBytes: 64, TTL: time.Minute},
		{MaxEntries: 8, MaxTotalBytes: 0, MaxValueBytes: 64, TTL: time.Minute},
		{MaxEntries: 8, MaxTotalBytes: 64, MaxValueBytes: -1, TTL: time.Minute},
		{MaxEntries: 8, MaxTotalBytes: 64, MaxValueBytes: 64, TTL: -time.Minute},
		{MaxEntries: 8, MaxTotalBytes: 63, MaxValueBytes: 64, TTL: time.Minute},
	} {
		if _, err := New(limits); err == nil {
			t.Errorf("New accepted invalid limits %+v", limits)
		}
	}
}
