package node

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
)

// R22/C-1: a snapshot entry skipped for an unsupported protocol still
// publishes its endpoint; the existing mapping there must not be pruned
// as feed-absent while other entries keep the snapshot partial.
func TestUnsupportedProtocolEntryProtectsOldMapping(t *testing.T) {
	db := r11OpenDB(t)
	src := r11Source(t, db, 1)
	oldID := r11Node(t, db, src, "8.8.8.8", 443, "old-user")

	drifted := json.RawMessage(`{"name":"d","type":"unsupported-proto","server":"8.8.8.8","port":443,"username":"new-user","password":"p-new"}`)
	elsewhere := json.RawMessage(`{"name":"e","type":"http","server":"8.8.4.4","port":443,"username":"else-user","password":"p-else"}`)
	if err := NewUpsertService(db).UpsertFromFetchResult(context.Background(), src, uuid.Nil, true,
		[]json.RawMessage{drifted, elsewhere}); err != nil {
		t.Fatal(err)
	}
	if !r11Mapped(t, db, src, oldID) {
		t.Fatal("old mapping pruned although its endpoint is still published with an unsupported protocol")
	}
}

// R22/C-1: an admitted replacement at the same endpoint supersedes the
// skipped-entry protection, matching the gate-rejection semantics.
func TestAdmittedEndpointSupersedesSkippedEntryProtection(t *testing.T) {
	db := r11OpenDB(t)
	src := r11Source(t, db, 1)
	oldID := r11Node(t, db, src, "8.8.8.8", 443, "old-user")

	drifted := json.RawMessage(`{"name":"d","type":"unsupported-proto","server":"8.8.8.8","port":443,"username":"new-user","password":"p-new"}`)
	admitted := json.RawMessage(`{"name":"a","type":"http","server":"8.8.8.8","port":443,"username":"admitted-user","password":"p-admitted"}`)
	if err := NewUpsertService(db).UpsertFromFetchResult(context.Background(), src, uuid.Nil, true,
		[]json.RawMessage{drifted, admitted}); err != nil {
		t.Fatal(err)
	}
	if r11Mapped(t, db, src, oldID) {
		t.Fatal("old mapping protected although an admitted replacement exists at the endpoint")
	}
}

// R22/C-1 decision (b): entries without a parseable endpoint (non-object
// JSON, unsupported protocol with an invalid port) cannot be located, so
// they do not protect old mappings from pruning.
func TestUnlocatableSkippedEntriesDoNotProtectOldMapping(t *testing.T) {
	db := r11OpenDB(t)
	src := r11Source(t, db, 1)
	oldID := r11Node(t, db, src, "8.8.8.8", 443, "old-user")

	junk := json.RawMessage(`"junk"`)
	badPort := json.RawMessage(`{"name":"d","type":"unsupported-proto","server":"8.8.8.8","port":99999}`)
	elsewhere := json.RawMessage(`{"name":"e","type":"http","server":"8.8.4.4","port":443,"username":"else-user","password":"p-else"}`)
	if err := NewUpsertService(db).UpsertFromFetchResult(context.Background(), src, uuid.Nil, true,
		[]json.RawMessage{junk, badPort, elsewhere}); err != nil {
		t.Fatal(err)
	}
	if r11Mapped(t, db, src, oldID) {
		t.Fatal("old mapping protected by an unlocatable skipped entry")
	}
}
