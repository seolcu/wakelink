package db

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func newTestDB(t *testing.T) *DB {
	t.Helper()
	d, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := d.Migrate(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return d
}

func TestCreateUserAndLookupByAPIKeyHash(t *testing.T) {
	d := newTestDB(t)
	ctx := context.Background()

	user, err := d.CreateUser(ctx, "Alice", "somehash")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	found, err := d.GetUserByAPIKeyHash(ctx, "somehash")
	if err != nil {
		t.Fatalf("lookup by hash: %v", err)
	}
	if found.ID != user.ID || found.DisplayName != "Alice" {
		t.Fatalf("unexpected user returned: %+v", found)
	}

	if _, err := d.GetUserByAPIKeyHash(ctx, "nonexistent"); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound for unknown hash, got %v", err)
	}
}

func TestCreatePairingCanonicalOrderingAndUniqueConstraint(t *testing.T) {
	d := newTestDB(t)
	ctx := context.Background()

	alice, _ := d.CreateUser(ctx, "Alice", "alice-hash")
	bob, _ := d.CreateUser(ctx, "Bob", "bob-hash")

	// Pass the higher id first -- CreatePairing must still store them in
	// canonical (lower id first) order.
	pairing, err := d.CreatePairing(ctx, bob.ID, alice.ID)
	if err != nil {
		t.Fatalf("create pairing: %v", err)
	}
	if pairing.UserAID != alice.ID || pairing.UserBID != bob.ID {
		t.Fatalf("expected canonical ordering (alice=%d, bob=%d), got a=%d b=%d", alice.ID, bob.ID, pairing.UserAID, pairing.UserBID)
	}

	if _, err := d.CreatePairing(ctx, alice.ID, bob.ID); err == nil {
		t.Fatalf("expected duplicate pairing to violate the UNIQUE constraint")
	}
}

func TestSetPermissionRejectsNonMember(t *testing.T) {
	d := newTestDB(t)
	ctx := context.Background()

	alice, _ := d.CreateUser(ctx, "Alice", "alice-hash")
	bob, _ := d.CreateUser(ctx, "Bob", "bob-hash")
	carol, _ := d.CreateUser(ctx, "Carol", "carol-hash")

	pairing, err := d.CreatePairing(ctx, alice.ID, bob.ID)
	if err != nil {
		t.Fatalf("create pairing: %v", err)
	}

	if err := d.SetPermission(ctx, pairing.ID, carol.ID, false); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound for non-member SetPermission, got %v", err)
	}
}

func TestAckTriggerDoubleAckReturnsErrNotFound(t *testing.T) {
	d := newTestDB(t)
	ctx := context.Background()

	alice, _ := d.CreateUser(ctx, "Alice", "alice-hash")
	bob, _ := d.CreateUser(ctx, "Bob", "bob-hash")
	pairing, _ := d.CreatePairing(ctx, alice.ID, bob.ID)

	trig, err := d.CreateTrigger(ctx, pairing.ID, bob.ID, alice.ID, "", "")
	if err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	if err := d.AckTrigger(ctx, trig.ID, alice.ID); err != nil {
		t.Fatalf("first ack: %v", err)
	}
	if err := d.AckTrigger(ctx, trig.ID, alice.ID); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound on double ack, got %v", err)
	}
}

func TestInviteExpiryAndMarkUsed(t *testing.T) {
	d := newTestDB(t)
	ctx := context.Background()

	alice, _ := d.CreateUser(ctx, "Alice", "alice-hash")

	inv, err := d.CreateInvite(ctx, "ABCD1234", alice.ID, 10*time.Minute)
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	if inv.Used {
		t.Fatalf("freshly created invite should not be marked used")
	}

	if err := d.MarkInviteUsed(ctx, inv.Code); err != nil {
		t.Fatalf("mark used: %v", err)
	}
	found, err := d.GetInvite(ctx, inv.Code)
	if err != nil {
		t.Fatalf("get invite: %v", err)
	}
	if !found.Used {
		t.Fatalf("expected invite to be marked used")
	}

	expired, err := d.CreateInvite(ctx, "EXPIRED1", alice.ID, -1*time.Second)
	if err != nil {
		t.Fatalf("create expired invite: %v", err)
	}
	if expired.ExpiresAt >= time.Now().Unix() {
		t.Fatalf("expected expires_at to already be in the past")
	}
}

func TestDeleteTriggersBefore(t *testing.T) {
	d := newTestDB(t)
	ctx := context.Background()
	a, err := d.CreateUser(ctx, "A", "hash-a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := d.CreateUser(ctx, "B", "hash-b")
	if err != nil {
		t.Fatal(err)
	}
	p, err := d.CreatePairing(ctx, a.ID, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	old, err := d.CreateTrigger(ctx, p.ID, a.ID, b.ID, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `UPDATE triggers SET created_at = ? WHERE id = ?`, time.Now().Add(-100*24*time.Hour).Unix(), old.ID); err != nil {
		t.Fatal(err)
	}
	recent, err := d.CreateTrigger(ctx, p.ID, a.ID, b.ID, "", "")
	if err != nil {
		t.Fatal(err)
	}

	n, err := d.DeleteTriggersBefore(ctx, time.Now().Add(-90*24*time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("expected 1 deleted, got %d (%v)", n, err)
	}
	if _, err := d.GetTrigger(ctx, old.ID); err != ErrNotFound {
		t.Fatalf("old trigger should be gone, got %v", err)
	}
	if _, err := d.GetTrigger(ctx, recent.ID); err != nil {
		t.Fatalf("recent trigger should remain: %v", err)
	}
}

func TestAcceptInviteAtomicValidationAndErrors(t *testing.T) {
	d := newTestDB(t)
	ctx := context.Background()
	now := time.Now()

	alice, err := d.CreateUser(ctx, "Alice", "hash-alice")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := d.CreateUser(ctx, "Bob", "hash-bob")
	if err != nil {
		t.Fatal(err)
	}
	carol, err := d.CreateUser(ctx, "Carol", "hash-carol")
	if err != nil {
		t.Fatal(err)
	}

	// Unknown code.
	if _, _, err := d.AcceptInvite(ctx, "MISSING1", bob.ID, now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown code: expected ErrNotFound, got %v", err)
	}

	// Expired code stays unused and returns ErrInviteExpired.
	if _, err := d.CreateInvite(ctx, "EXPIRED2", alice.ID, -time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.AcceptInvite(ctx, "EXPIRED2", bob.ID, now); !errors.Is(err, ErrInviteExpired) {
		t.Fatalf("expired code: expected ErrInviteExpired, got %v", err)
	}
	if inv, err := d.GetInvite(ctx, "EXPIRED2"); err != nil || inv.Used {
		t.Fatalf("expired invite should remain unused, got inv=%+v err=%v", inv, err)
	}

	// Self-pairing stays unused and returns ErrSelfPairing.
	if _, err := d.CreateInvite(ctx, "VALID123", alice.ID, 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.AcceptInvite(ctx, "VALID123", alice.ID, now); !errors.Is(err, ErrSelfPairing) {
		t.Fatalf("self pairing: expected ErrSelfPairing, got %v", err)
	}
	if inv, err := d.GetInvite(ctx, "VALID123"); err != nil || inv.Used {
		t.Fatalf("invite should remain unused after self-accept error, got inv=%+v err=%v", inv, err)
	}

	// Happy path: canonical ordering, returns inviter name, marks invite used.
	pairing, inviterName, err := d.AcceptInvite(ctx, "VALID123", bob.ID, now)
	if err != nil {
		t.Fatalf("accept invite: %v", err)
	}
	if inviterName != "Alice" {
		t.Fatalf("inviterName = %q, want Alice", inviterName)
	}
	if pairing.UserAID != alice.ID || pairing.UserBID != bob.ID || !pairing.ACanWakeB || !pairing.BCanWakeA || !pairing.AAcceptsFromB || !pairing.BAcceptsFromA {
		t.Fatalf("unexpected pairing: %+v", pairing)
	}
	if inv, err := d.GetInvite(ctx, "VALID123"); err != nil || !inv.Used {
		t.Fatalf("invite should be marked used, got inv=%+v err=%v", inv, err)
	}

	// Reusing a consumed invite returns ErrInviteUsed.
	if _, _, err := d.AcceptInvite(ctx, "VALID123", carol.ID, now); !errors.Is(err, ErrInviteUsed) {
		t.Fatalf("reused invite: expected ErrInviteUsed, got %v", err)
	}

	// Already-paired returns ErrAlreadyPaired and leaves the new invite unused.
	if _, err := d.CreateInvite(ctx, "SECOND12", bob.ID, 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.AcceptInvite(ctx, "SECOND12", alice.ID, now); !errors.Is(err, ErrAlreadyPaired) {
		t.Fatalf("duplicate pairing: expected ErrAlreadyPaired, got %v", err)
	}
	if inv, err := d.GetInvite(ctx, "SECOND12"); err != nil || inv.Used {
		t.Fatalf("invite should remain unused after ErrAlreadyPaired, got inv=%+v err=%v", inv, err)
	}
}

func TestAcceptInviteConcurrentSingleWinner(t *testing.T) {
	d := newTestDB(t)
	ctx := context.Background()

	alice, err := d.CreateUser(ctx, "Alice", "hash-alice")
	if err != nil {
		t.Fatal(err)
	}
	const n = 10
	accepters := make([]*User, n)
	for i := range accepters {
		u, err := d.CreateUser(ctx, "User", "hash-"+string(rune('a'+i)))
		if err != nil {
			t.Fatal(err)
		}
		accepters[i] = u
	}

	if _, err := d.CreateInvite(ctx, "RACECODE", alice.ID, 10*time.Minute); err != nil {
		t.Fatal(err)
	}

	start := make(chan struct{})
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range accepters {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			_, _, errs[idx] = d.AcceptInvite(ctx, "RACECODE", accepters[idx].ID, time.Now())
		}(i)
	}
	close(start)
	wg.Wait()

	winners, usedErrs := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			winners++
		case errors.Is(err, ErrInviteUsed):
			usedErrs++
		default:
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if winners != 1 || usedErrs != n-1 {
		t.Fatalf("expected 1 winner and %d ErrInviteUsed, got winners=%d usedErrs=%d", n-1, winners, usedErrs)
	}

	pairings, err := d.ListPairingsForUser(ctx, alice.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(pairings) != 1 {
		t.Fatalf("expected exactly 1 pairing for Alice, got %d", len(pairings))
	}
}
