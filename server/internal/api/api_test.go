package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"wakelink/internal/db"
	"wakelink/internal/fcm"
	"wakelink/internal/metrics"
	"wakelink/internal/ratelimit"
)

// fakeSender records what it was asked to send instead of calling real FCM.
// Setting err makes every send fail with it, to exercise error paths.
type fakeSender struct {
	sent     []string
	messages []fcm.WakeMessage
	err      error
}

func (f *fakeSender) SendWakeTrigger(ctx context.Context, token string, msg fcm.WakeMessage) (string, error) {
	f.sent = append(f.sent, token)
	f.messages = append(f.messages, msg)
	if f.err != nil {
		return "", f.err
	}
	return "fake-msg-id", nil
}

func newTestServer(t *testing.T) (*Server, *fakeSender) {
	t.Helper()
	database, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := database.Migrate(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	sender := &fakeSender{}
	return &Server{
		DB:  database,
		FCM: sender,
		RateLimit: ratelimit.Limiter{
			Cooldown: time.Second,
			DailyCap: 20,
		},
		InviteTTL: 10 * time.Minute,
		Metrics:   &metrics.Counters{},
		Version:   "test",
	}, sender
}

func doJSON(t *testing.T, handler http.Handler, method, path, apiKey string, body interface{}) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

// TestRegisterInvitePairTriggerAckFlow exercises the full happy path plus
// the permission-revocation guard: register two users, pair them via
// invite code, trigger a wake in one direction, ack it, then confirm that
// revoking that direction's permission actually blocks a further trigger.
func TestRegisterInvitePairTriggerAckFlow(t *testing.T) {
	s, sender := newTestServer(t)
	router := s.Router()

	rec := doJSON(t, router, http.MethodPost, "/v1/register", "", registerRequest{DisplayName: "Alice", FCMToken: "alice-token"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("register alice: status %d body %s", rec.Code, rec.Body.String())
	}
	var alice registerResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &alice); err != nil {
		t.Fatalf("decode alice register: %v", err)
	}

	rec = doJSON(t, router, http.MethodPost, "/v1/register", "", registerRequest{DisplayName: "Bob", FCMToken: "bob-token"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("register bob: status %d body %s", rec.Code, rec.Body.String())
	}
	var bob registerResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &bob); err != nil {
		t.Fatalf("decode bob register: %v", err)
	}

	rec = doJSON(t, router, http.MethodPost, "/v1/invites", alice.APIKey, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create invite: status %d body %s", rec.Code, rec.Body.String())
	}
	var invite struct {
		PairingCode string `json:"pairing_code"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &invite); err != nil {
		t.Fatalf("decode invite: %v", err)
	}

	rec = doJSON(t, router, http.MethodPost, "/v1/invites/accept", bob.APIKey, acceptInviteRequest{Code: invite.PairingCode})
	if rec.Code != http.StatusCreated {
		t.Fatalf("accept invite: status %d body %s", rec.Code, rec.Body.String())
	}
	var accepted struct {
		PairingID int64 `json:"pairing_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &accepted); err != nil {
		t.Fatalf("decode accept: %v", err)
	}

	triggerPath := "/v1/pairings/" + strconv.FormatInt(accepted.PairingID, 10) + "/trigger"

	// bob wakes alice
	rec = doJSON(t, router, http.MethodPost, triggerPath, bob.APIKey, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("trigger: status %d body %s", rec.Code, rec.Body.String())
	}
	var triggered struct {
		TriggerID int64 `json:"trigger_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &triggered); err != nil {
		t.Fatalf("decode trigger: %v", err)
	}

	if len(sender.sent) != 1 || sender.sent[0] != "alice-token" {
		t.Fatalf("expected exactly one push to alice-token, got %+v", sender.sent)
	}

	// alice acks
	ackPath := "/v1/triggers/" + strconv.FormatInt(triggered.TriggerID, 10) + "/ack"
	rec = doJSON(t, router, http.MethodPost, ackPath, alice.APIKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("ack: status %d body %s", rec.Code, rec.Body.String())
	}

	// double-ack should fail (already acked)
	rec = doJSON(t, router, http.MethodPost, ackPath, alice.APIKey, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on double-ack, got status %d body %s", rec.Code, rec.Body.String())
	}

	// bob revokes his own permission to wake alice
	allowed := false
	patchPath := "/v1/pairings/" + strconv.FormatInt(accepted.PairingID, 10)
	rec = doJSON(t, router, http.MethodPatch, patchPath, bob.APIKey, patchPairingRequest{ICanWakeThem: &allowed})
	if rec.Code != http.StatusOK {
		t.Fatalf("patch pairing: status %d body %s", rec.Code, rec.Body.String())
	}

	// bob's next trigger attempt must now be forbidden
	rec = doJSON(t, router, http.MethodPost, triggerPath, bob.APIKey, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected forbidden after revoking permission, got status %d body %s", rec.Code, rec.Body.String())
	}

	// alice's direction is untouched -- she can still wake bob
	rec = doJSON(t, router, http.MethodPost, triggerPath, alice.APIKey, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("alice trigger after bob's revoke: status %d body %s", rec.Code, rec.Body.String())
	}
}

func TestRateLimitCooldown(t *testing.T) {
	s, _ := newTestServer(t)
	s.RateLimit.Cooldown = time.Hour // force the cooldown to definitely still be active on the 2nd call
	router := s.Router()

	rec := doJSON(t, router, http.MethodPost, "/v1/register", "", registerRequest{DisplayName: "Alice", FCMToken: "alice-token"})
	var alice registerResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &alice)

	rec = doJSON(t, router, http.MethodPost, "/v1/register", "", registerRequest{DisplayName: "Bob", FCMToken: "bob-token"})
	var bob registerResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &bob)

	rec = doJSON(t, router, http.MethodPost, "/v1/invites", alice.APIKey, nil)
	var invite struct {
		PairingCode string `json:"pairing_code"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &invite)

	rec = doJSON(t, router, http.MethodPost, "/v1/invites/accept", bob.APIKey, acceptInviteRequest{Code: invite.PairingCode})
	var accepted struct {
		PairingID int64 `json:"pairing_id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &accepted)

	triggerPath := "/v1/pairings/" + strconv.FormatInt(accepted.PairingID, 10) + "/trigger"

	rec = doJSON(t, router, http.MethodPost, triggerPath, bob.APIKey, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("first trigger: status %d body %s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, router, http.MethodPost, triggerPath, bob.APIKey, nil)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 during cooldown, got status %d body %s", rec.Code, rec.Body.String())
	}
}

func register(t *testing.T, router http.Handler, name, token string) registerResponse {
	t.Helper()
	rec := doJSON(t, router, http.MethodPost, "/v1/register", "", registerRequest{DisplayName: name, FCMToken: token})
	if rec.Code != http.StatusCreated {
		t.Fatalf("register %s: status %d body %s", name, rec.Code, rec.Body.String())
	}
	var out registerResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode register %s: %v", name, err)
	}
	return out
}

func createInvite(t *testing.T, router http.Handler, apiKey string) string {
	t.Helper()
	rec := doJSON(t, router, http.MethodPost, "/v1/invites", apiKey, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create invite: status %d body %s", rec.Code, rec.Body.String())
	}
	var invite struct {
		PairingCode string `json:"pairing_code"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &invite); err != nil {
		t.Fatalf("decode invite: %v", err)
	}
	return invite.PairingCode
}

// pairUp registers Alice and Bob and pairs them, returning both
// identities and the pairing id.
func pairUp(t *testing.T, router http.Handler) (alice, bob registerResponse, pairingID int64) {
	t.Helper()
	alice = register(t, router, "Alice", "alice-token")
	bob = register(t, router, "Bob", "bob-token")
	code := createInvite(t, router, alice.APIKey)
	rec := doJSON(t, router, http.MethodPost, "/v1/invites/accept", bob.APIKey, acceptInviteRequest{Code: code})
	if rec.Code != http.StatusCreated {
		t.Fatalf("accept invite: status %d body %s", rec.Code, rec.Body.String())
	}
	var accepted struct {
		PairingID int64 `json:"pairing_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &accepted); err != nil {
		t.Fatalf("decode accept: %v", err)
	}
	return alice, bob, accepted.PairingID
}

func pairingPath(id int64) string { return "/v1/pairings/" + strconv.FormatInt(id, 10) }

func listPairings(t *testing.T, router http.Handler, apiKey string) []pairingView {
	t.Helper()
	rec := doJSON(t, router, http.MethodGet, "/v1/pairings", apiKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list pairings: status %d body %s", rec.Code, rec.Body.String())
	}
	var out []pairingView
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode pairings: %v", err)
	}
	return out
}

// Regression: triggers.pairing_id is a non-cascading FK with foreign_keys
// on, so deleting a pairing with any trigger history used to 500.
func TestDeletePairingWithTriggerHistory(t *testing.T) {
	s, _ := newTestServer(t)
	router := s.Router()
	alice, bob, pairingID := pairUp(t, router)

	rec := doJSON(t, router, http.MethodPost, pairingPath(pairingID)+"/trigger", bob.APIKey, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("trigger: status %d body %s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, router, http.MethodDelete, pairingPath(pairingID), alice.APIKey, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete pairing: status %d body %s", rec.Code, rec.Body.String())
	}
	if got := listPairings(t, router, bob.APIKey); len(got) != 0 {
		t.Fatalf("expected bob to have no pairings after alice unpaired, got %+v", got)
	}
	rec = doJSON(t, router, http.MethodPost, pairingPath(pairingID)+"/trigger", bob.APIKey, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("trigger after delete: expected 404, got %d", rec.Code)
	}
}

func TestNonMemberCannotTouchPairing(t *testing.T) {
	s, _ := newTestServer(t)
	router := s.Router()
	_, _, pairingID := pairUp(t, router)
	mallory := register(t, router, "Mallory", "mallory-token")

	rec := doJSON(t, router, http.MethodPost, pairingPath(pairingID)+"/trigger", mallory.APIKey, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-member trigger: expected 403, got %d", rec.Code)
	}
	rec = doJSON(t, router, http.MethodGet, "/v1/triggers?pairing_id="+strconv.FormatInt(pairingID, 10), mallory.APIKey, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-member list triggers: expected 403, got %d", rec.Code)
	}
	allowed := true
	rec = doJSON(t, router, http.MethodPatch, pairingPath(pairingID), mallory.APIKey, patchPairingRequest{ICanWakeThem: &allowed})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("non-member patch: expected 404, got %d", rec.Code)
	}
	rec = doJSON(t, router, http.MethodDelete, pairingPath(pairingID), mallory.APIKey, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("non-member delete: expected 404, got %d", rec.Code)
	}
}

func TestInviteAcceptErrors(t *testing.T) {
	s, _ := newTestServer(t)
	router := s.Router()
	alice := register(t, router, "Alice", "alice-token")
	bob := register(t, router, "Bob", "bob-token")
	carol := register(t, router, "Carol", "carol-token")

	accept := func(apiKey, code string) int {
		return doJSON(t, router, http.MethodPost, "/v1/invites/accept", apiKey, acceptInviteRequest{Code: code}).Code
	}

	code := createInvite(t, router, alice.APIKey)
	if got := accept(alice.APIKey, code); got != http.StatusBadRequest {
		t.Fatalf("self-accept: expected 400, got %d", got)
	}
	if got := accept(bob.APIKey, "NOSUCHCD"); got != http.StatusNotFound {
		t.Fatalf("unknown code: expected 404, got %d", got)
	}
	if got := accept(bob.APIKey, code); got != http.StatusCreated {
		t.Fatalf("first accept: expected 201, got %d", got)
	}
	if got := accept(carol.APIKey, code); got != http.StatusConflict {
		t.Fatalf("reuse code: expected 409, got %d", got)
	}
	if got := accept(alice.APIKey, createInvite(t, router, bob.APIKey)); got != http.StatusConflict {
		t.Fatalf("duplicate pairing: expected 409, got %d", got)
	}

	s.InviteTTL = -time.Minute
	if got := accept(carol.APIKey, createInvite(t, router, alice.APIKey)); got != http.StatusGone {
		t.Fatalf("expired code: expected 410, got %d", got)
	}
}

func TestPurgeExpiredInvites(t *testing.T) {
	s, _ := newTestServer(t)
	router := s.Router()
	alice := register(t, router, "Alice", "alice-token")
	live := createInvite(t, router, alice.APIKey)
	s.InviteTTL = -time.Minute
	dead := createInvite(t, router, alice.APIKey)

	n, err := s.DB.DeleteExpiredInvites(context.Background(), time.Now())
	if err != nil || n != 1 {
		t.Fatalf("purge: n=%d err=%v, want 1 deleted", n, err)
	}
	if _, err := s.DB.GetInvite(context.Background(), dead); err != db.ErrNotFound {
		t.Fatalf("expired invite still present: %v", err)
	}
	if _, err := s.DB.GetInvite(context.Background(), live); err != nil {
		t.Fatalf("live invite was purged: %v", err)
	}
}

func TestUnregisteredTokenIsCleared(t *testing.T) {
	s, sender := newTestServer(t)
	router := s.Router()
	alice, bob, pairingID := pairUp(t, router)

	sender.err = fmt.Errorf("%w: token gone", fcm.ErrUnregistered)
	rec := doJSON(t, router, http.MethodPost, pairingPath(pairingID)+"/trigger", bob.APIKey, nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("trigger with dead token: expected 422, got %d body %s", rec.Code, rec.Body.String())
	}
	u, err := s.DB.GetUserByID(context.Background(), alice.UserID)
	if err != nil {
		t.Fatalf("get alice: %v", err)
	}
	if u.FCMToken.Valid {
		t.Fatalf("expected alice's dead token to be cleared, still %q", u.FCMToken.String)
	}

	// Further attempts fail fast without calling FCM at all.
	sender.err = nil
	sent := len(sender.sent)
	s.RateLimit.Cooldown = 0
	rec = doJSON(t, router, http.MethodPost, pairingPath(pairingID)+"/trigger", bob.APIKey, nil)
	if rec.Code != http.StatusUnprocessableEntity || len(sender.sent) != sent {
		t.Fatalf("expected fast 422 without a push, got %d (sends %d -> %d)", rec.Code, sent, len(sender.sent))
	}
}

func TestListTriggersReflectsAck(t *testing.T) {
	s, _ := newTestServer(t)
	router := s.Router()
	alice, bob, pairingID := pairUp(t, router)

	rec := doJSON(t, router, http.MethodPost, pairingPath(pairingID)+"/trigger", bob.APIKey, nil)
	var triggered struct {
		TriggerID int64 `json:"trigger_id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &triggered)

	list := func() []triggerView {
		rec := doJSON(t, router, http.MethodGet, "/v1/triggers?pairing_id="+strconv.FormatInt(pairingID, 10), bob.APIKey, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("list triggers: status %d body %s", rec.Code, rec.Body.String())
		}
		var out []triggerView
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}

	got := list()
	if len(got) != 1 || got[0].ID != triggered.TriggerID || got[0].AckReceivedAt != nil || got[0].SendStatus != "sent" {
		t.Fatalf("before ack: unexpected triggers %+v", got)
	}

	// Only the recipient may ack.
	ackPath := "/v1/triggers/" + strconv.FormatInt(triggered.TriggerID, 10) + "/ack"
	if rec := doJSON(t, router, http.MethodPost, ackPath, bob.APIKey, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("sender ack: expected 404, got %d", rec.Code)
	}
	if rec := doJSON(t, router, http.MethodPost, ackPath, alice.APIKey, nil); rec.Code != http.StatusOK {
		t.Fatalf("recipient ack: expected 200, got %d", rec.Code)
	}
	if got := list(); got[0].AckReceivedAt == nil {
		t.Fatalf("after ack: ack_received_at still null")
	}
}

func TestMeGetPatchDelete(t *testing.T) {
	s, _ := newTestServer(t)
	router := s.Router()
	alice, bob, pairingID := pairUp(t, router)
	if rec := doJSON(t, router, http.MethodPost, pairingPath(pairingID)+"/trigger", bob.APIKey, nil); rec.Code != http.StatusCreated {
		t.Fatalf("trigger: %d", rec.Code)
	}
	_ = createInvite(t, router, alice.APIKey)

	rec := doJSON(t, router, http.MethodGet, "/v1/me", alice.APIKey, nil)
	var me meView
	_ = json.Unmarshal(rec.Body.Bytes(), &me)
	if rec.Code != http.StatusOK || me.UserID != alice.UserID || me.DisplayName != "Alice" {
		t.Fatalf("get me: status %d body %s", rec.Code, rec.Body.String())
	}

	if rec := doJSON(t, router, http.MethodPatch, "/v1/me", alice.APIKey, patchMeRequest{DisplayName: "   "}); rec.Code != http.StatusBadRequest {
		t.Fatalf("blank rename: expected 400, got %d", rec.Code)
	}
	if rec := doJSON(t, router, http.MethodPatch, "/v1/me", alice.APIKey, patchMeRequest{DisplayName: strings.Repeat("가", maxDisplayNameLength+1)}); rec.Code != http.StatusBadRequest {
		t.Fatalf("too-long rename: expected 400, got %d", rec.Code)
	}
	if rec := doJSON(t, router, http.MethodPatch, "/v1/me", alice.APIKey, patchMeRequest{DisplayName: "  앨리스 "}); rec.Code != http.StatusOK {
		t.Fatalf("rename: expected 200, got %d body %s", rec.Code, rec.Body.String())
	}
	if got := listPairings(t, router, bob.APIKey); len(got) != 1 || got[0].OtherUserName != "앨리스" {
		t.Fatalf("bob should see the trimmed new name, got %+v", got)
	}

	if rec := doJSON(t, router, http.MethodDelete, "/v1/me", alice.APIKey, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete me: expected 204, got %d body %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, router, http.MethodGet, "/v1/me", alice.APIKey, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("deleted key: expected 401, got %d", rec.Code)
	}
	if got := listPairings(t, router, bob.APIKey); len(got) != 0 {
		t.Fatalf("bob should have no pairings after alice deleted her account, got %+v", got)
	}
}

func TestReadJSONRejectsOversizedBody(t *testing.T) {
	s, _ := newTestServer(t)
	router := s.Router()

	oversized := strings.Repeat("x", maxRequestBodyBytes+1)
	rec := doJSON(t, router, http.MethodPost, "/v1/register", "", registerRequest{DisplayName: oversized})
	if rec.Code == http.StatusCreated {
		t.Fatalf("expected oversized body to be rejected, got status %d", rec.Code)
	}
}

func TestListPairingsRespectsLimit(t *testing.T) {
	s, _ := newTestServer(t)
	router := s.Router()
	alice := register(t, router, "Alice", "alice-token")

	for i := 0; i < 3; i++ {
		code := createInvite(t, router, alice.APIKey)
		partner := register(t, router, fmt.Sprintf("Partner%d", i), fmt.Sprintf("partner-%d-token", i))
		rec := doJSON(t, router, http.MethodPost, "/v1/invites/accept", partner.APIKey, acceptInviteRequest{Code: code})
		if rec.Code != http.StatusCreated {
			t.Fatalf("accept invite %d: status %d body %s", i, rec.Code, rec.Body.String())
		}
	}

	rec := doJSON(t, router, http.MethodGet, "/v1/pairings?limit=2", alice.APIKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list pairings: status %d body %s", rec.Code, rec.Body.String())
	}
	var pairings []pairingView
	if err := json.Unmarshal(rec.Body.Bytes(), &pairings); err != nil {
		t.Fatalf("decode pairings: %v", err)
	}
	if len(pairings) != 2 {
		t.Fatalf("expected 2 pairings with limit=2, got %d", len(pairings))
	}
}

func TestVersionEndpoint(t *testing.T) {
	s, _ := newTestServer(t)
	router := s.Router()

	rec := doJSON(t, router, http.MethodGet, "/version", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("version: status %d body %s", rec.Code, rec.Body.String())
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode version: %v", err)
	}
	if body["service"] != "wakelinkd" || body["go_version"] == "" {
		t.Fatalf("unexpected version body: %+v", body)
	}
}

func TestMetricsCountsTriggers(t *testing.T) {
	s, _ := newTestServer(t)
	router := s.Router()
	alice, bob, pairingID := pairUp(t, router)

	rec := doJSON(t, router, http.MethodPost, pairingPath(pairingID)+"/trigger", bob.APIKey, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("trigger: status %d body %s", rec.Code, rec.Body.String())
	}
	var triggered struct {
		TriggerID int64 `json:"trigger_id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &triggered)

	ackPath := "/v1/triggers/" + strconv.FormatInt(triggered.TriggerID, 10) + "/ack"
	rec = doJSON(t, router, http.MethodPost, ackPath, alice.APIKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("ack: status %d body %s", rec.Code, rec.Body.String())
	}

	if rec := doJSON(t, router, http.MethodGet, "/v1/metrics", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated metrics: expected 401, got %d", rec.Code)
	}
	rec = doJSON(t, router, http.MethodGet, "/v1/metrics", alice.APIKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("metrics: status %d body %s", rec.Code, rec.Body.String())
	}
	var counts map[string]int64
	if err := json.Unmarshal(rec.Body.Bytes(), &counts); err != nil {
		t.Fatalf("decode metrics: %v", err)
	}
	if counts["triggers_sent"] < 1 {
		t.Fatalf("expected triggers_sent >= 1, got %+v", counts)
	}
	if counts["triggers_acked"] < 1 {
		t.Fatalf("expected triggers_acked >= 1, got %+v", counts)
	}
}

func TestRateLimitDailyCap(t *testing.T) {
	s, _ := newTestServer(t)
	s.RateLimit.Cooldown = 0
	s.RateLimit.DailyCap = 1
	router := s.Router()
	_, bob, pairingID := pairUp(t, router)

	rec := doJSON(t, router, http.MethodPost, pairingPath(pairingID)+"/trigger", bob.APIKey, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("first trigger: status %d body %s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, router, http.MethodPost, pairingPath(pairingID)+"/trigger", bob.APIKey, nil)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 at daily cap, got status %d body %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "daily") {
		t.Fatalf("expected daily-cap error message, got body %s", rec.Body.String())
	}
}

func TestTriggerFcmSendFailureReturnsBadGateway(t *testing.T) {
	s, sender := newTestServer(t)
	sender.err = errors.New("boom")
	router := s.Router()
	_, bob, pairingID := pairUp(t, router)

	rec := doJSON(t, router, http.MethodPost, pairingPath(pairingID)+"/trigger", bob.APIKey, nil)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on fcm send failure, got status %d body %s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, router, http.MethodGet, "/v1/triggers?pairing_id="+strconv.FormatInt(pairingID, 10), bob.APIKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list triggers: status %d body %s", rec.Code, rec.Body.String())
	}
	var triggers []triggerView
	if err := json.Unmarshal(rec.Body.Bytes(), &triggers); err != nil {
		t.Fatalf("decode triggers: %v", err)
	}
	if len(triggers) != 1 {
		t.Fatalf("expected exactly one trigger row, got %d", len(triggers))
	}
	if triggers[0].SendStatus != "fcm_error" || triggers[0].SendError == nil {
		t.Fatalf("expected fcm_error send status with an error message, got %+v", triggers[0])
	}
}

func TestRotateApiKeyInvalidatesOldKey(t *testing.T) {
	s, _ := newTestServer(t)
	router := s.Router()
	alice := register(t, router, "Alice", "alice-token")

	rec := doJSON(t, router, http.MethodPost, "/v1/me/rotate-key", alice.APIKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("rotate key: status %d body %s", rec.Code, rec.Body.String())
	}
	var rotated struct {
		APIKey string `json:"api_key"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rotated); err != nil {
		t.Fatalf("decode rotate response: %v", err)
	}
	if rotated.APIKey == "" || rotated.APIKey == alice.APIKey {
		t.Fatalf("expected a fresh, non-empty api key, got %q", rotated.APIKey)
	}

	if rec := doJSON(t, router, http.MethodGet, "/v1/me", alice.APIKey, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected old key to be invalidated, got status %d", rec.Code)
	}
	if rec := doJSON(t, router, http.MethodGet, "/v1/me", rotated.APIKey, nil); rec.Code != http.StatusOK {
		t.Fatalf("expected new key to work, got status %d body %s", rec.Code, rec.Body.String())
	}
}

func TestDownloadRedirect(t *testing.T) {
	s, _ := newTestServer(t)
	if rec := doJSON(t, s.Router(), http.MethodGet, "/download", "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("download without DownloadURL: expected 404, got %d", rec.Code)
	}

	s.DownloadURL = "https://example.com/wakelink.apk"
	rec := doJSON(t, s.Router(), http.MethodGet, "/download", "", nil)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != s.DownloadURL {
		t.Fatalf("expected 302 to %s, got %d Location=%q", s.DownloadURL, rec.Code, rec.Header().Get("Location"))
	}
}

func TestRegisterIsThrottledPerIP(t *testing.T) {
	s, _ := newTestServer(t)
	s.RegisterLimit = ratelimit.NewWindow(2, time.Hour)
	router := s.Router()

	for i := 0; i < 2; i++ {
		register(t, router, fmt.Sprintf("User%d", i), "")
	}
	if rec := doJSON(t, router, http.MethodPost, "/v1/register", "", registerRequest{DisplayName: "One too many"}); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d", rec.Code)
	}

	// Spoofable headers don't buy a fresh allowance...
	req := httptest.NewRequest(http.MethodPost, "/v1/register", strings.NewReader(`{"display_name":"Sneaky"}`))
	req.Header.Set("X-Real-IP", "203.0.113.9")
	req.Header.Set("True-Client-IP", "203.0.113.9")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("spoofed X-Real-IP: expected 429, got %d", rec.Code)
	}
	// ...while the proxy-set X-Forwarded-For identifies a different client.
	req = httptest.NewRequest(http.MethodPost, "/v1/register", strings.NewReader(`{"display_name":"Elsewhere"}`))
	req.Header.Set("X-Forwarded-For", "198.51.100.7")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("different client: expected 201, got %d", rec.Code)
	}
}

func TestWakesRefusedWhileRecipientIsNotAccepting(t *testing.T) {
	s, sender := newTestServer(t)
	s.RateLimit.Cooldown = 0
	router := s.Router()
	alice, bob, pairingID := pairUp(t, router)

	if rec := doJSON(t, router, http.MethodPut, "/v1/me/accepting", alice.APIKey, map[string]any{}); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing field: expected 400, got %d", rec.Code)
	}
	if rec := doJSON(t, router, http.MethodPut, "/v1/me/accepting", alice.APIKey, map[string]bool{"accepting": false}); rec.Code != http.StatusNoContent {
		t.Fatalf("switch off: status %d", rec.Code)
	}
	if got := listPairings(t, router, bob.APIKey); got[0].TheyAcceptWakes {
		t.Fatalf("Bob should see that Alice isn't accepting wakes")
	}
	rec := doJSON(t, router, http.MethodPost, pairingPath(pairingID)+"/trigger", bob.APIKey, nil)
	if rec.Code != http.StatusConflict || len(sender.messages) != 0 {
		t.Fatalf("expected 409 and no push, got %d with %d pushes", rec.Code, len(sender.messages))
	}

	doJSON(t, router, http.MethodPut, "/v1/me/accepting", alice.APIKey, map[string]bool{"accepting": true})
	if got := listPairings(t, router, bob.APIKey); !got[0].TheyAcceptWakes {
		t.Fatalf("Bob should see Alice accepting again")
	}
	if rec := doJSON(t, router, http.MethodPost, pairingPath(pairingID)+"/trigger", bob.APIKey, nil); rec.Code != http.StatusCreated {
		t.Fatalf("after switching back on: status %d", rec.Code)
	}
}

func TestTemporaryPauseEndsByItself(t *testing.T) {
	s, _ := newTestServer(t)
	s.RateLimit.Cooldown = 0
	router := s.Router()
	alice, bob, pairingID := pairUp(t, router)

	for _, bad := range []int64{time.Now().Unix() - 10, time.Now().Add(8 * 24 * time.Hour).Unix()} {
		body := map[string]any{"accepting": false, "resume_at": bad}
		if rec := doJSON(t, router, http.MethodPut, "/v1/me/accepting", alice.APIKey, body); rec.Code != http.StatusBadRequest {
			t.Fatalf("resume_at %d: expected 400, got %d", bad, rec.Code)
		}
	}

	body := map[string]any{"accepting": false, "resume_at": time.Now().Add(time.Hour).Unix()}
	if rec := doJSON(t, router, http.MethodPut, "/v1/me/accepting", alice.APIKey, body); rec.Code != http.StatusNoContent {
		t.Fatalf("pause: status %d", rec.Code)
	}
	if rec := doJSON(t, router, http.MethodPost, pairingPath(pairingID)+"/trigger", bob.APIKey, nil); rec.Code != http.StatusConflict {
		t.Fatalf("while paused: expected 409, got %d", rec.Code)
	}

	// The pause runs out without Alice's phone ever saying so.
	past := time.Now().Unix() - 1
	if _, err := s.DB.ExecContext(context.Background(), `UPDATE users SET accepting_resumes_at = ? WHERE id = ?`, past, alice.UserID); err != nil {
		t.Fatal(err)
	}
	if got := listPairings(t, router, bob.APIKey); !got[0].TheyAcceptWakes {
		t.Fatalf("Bob should see Alice accepting once the pause ended")
	}
	if rec := doJSON(t, router, http.MethodPost, pairingPath(pairingID)+"/trigger", bob.APIKey, nil); rec.Code != http.StatusCreated {
		t.Fatalf("after the pause: status %d", rec.Code)
	}

	// Switching on clears the timer; switching off without one is indefinite.
	doJSON(t, router, http.MethodPut, "/v1/me/accepting", alice.APIKey, map[string]bool{"accepting": true})
	doJSON(t, router, http.MethodPut, "/v1/me/accepting", alice.APIKey, map[string]bool{"accepting": false})
	if got := listPairings(t, router, bob.APIKey); got[0].TheyAcceptWakes {
		t.Fatalf("switched off with no timer should stay off")
	}
}

func TestReceiverCanRefuseOneContact(t *testing.T) {
	s, sender := newTestServer(t)
	s.RateLimit.Cooldown = 0
	router := s.Router()
	alice, bob, pairingID := pairUp(t, router)

	// Alice stops accepting wakes from Bob (her side, not his permission).
	if rec := doJSON(t, router, http.MethodPatch, pairingPath(pairingID), alice.APIKey, map[string]bool{"i_accept_from_them": false}); rec.Code != http.StatusOK {
		t.Fatalf("patch: status %d body %s", rec.Code, rec.Body.String())
	}
	if got := listPairings(t, router, alice.APIKey)[0]; got.IAcceptFromThem || !got.TheyAcceptWakes || !got.ICanWakeThem {
		t.Fatalf("Alice's own view should only change her inbound switch: %+v", got)
	}
	if got := listPairings(t, router, bob.APIKey)[0]; got.TheyAcceptWakes || !got.ICanWakeThem {
		t.Fatalf("Bob should see Alice not accepting, while keeping his permission: %+v", got)
	}
	if rec := doJSON(t, router, http.MethodPost, pairingPath(pairingID)+"/trigger", bob.APIKey, nil); rec.Code != http.StatusConflict || len(sender.messages) != 0 {
		t.Fatalf("Bob's wake: expected 409 and no push, got %d", rec.Code)
	}
	// Alice can still wake Bob.
	if rec := doJSON(t, router, http.MethodPost, pairingPath(pairingID)+"/trigger", alice.APIKey, nil); rec.Code != http.StatusCreated {
		t.Fatalf("Alice's wake: status %d", rec.Code)
	}
	// Bob can't flip Alice's switch: his i_accept_from_them is about Alice's wakes to him.
	doJSON(t, router, http.MethodPatch, pairingPath(pairingID), bob.APIKey, map[string]bool{"i_accept_from_them": true})
	if rec := doJSON(t, router, http.MethodPost, pairingPath(pairingID)+"/trigger", bob.APIKey, nil); rec.Code != http.StatusConflict {
		t.Fatalf("Bob must not be able to undo Alice's choice, got %d", rec.Code)
	}

	doJSON(t, router, http.MethodPatch, pairingPath(pairingID), alice.APIKey, map[string]bool{"i_accept_from_them": true})
	if rec := doJSON(t, router, http.MethodPost, pairingPath(pairingID)+"/trigger", bob.APIKey, nil); rec.Code != http.StatusCreated {
		t.Fatalf("after Alice re-accepts: status %d", rec.Code)
	}
	if rec := doJSON(t, router, http.MethodPatch, pairingPath(pairingID), alice.APIKey, map[string]any{}); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty patch: expected 400, got %d", rec.Code)
	}
}

func TestDismissTrigger(t *testing.T) {
	s, _ := newTestServer(t)
	router := s.Router()
	alice, bob, pairingID := pairUp(t, router)
	carol := register(t, router, "Carol", "carol-token")

	rec := doJSON(t, router, http.MethodPost, pairingPath(pairingID)+"/trigger", bob.APIKey, nil)
	var triggered struct {
		TriggerID int64 `json:"trigger_id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &triggered)
	path := "/v1/triggers/" + strconv.FormatInt(triggered.TriggerID, 10) + "/dismiss"

	// Only the person woken can say they stopped it.
	for name, key := range map[string]string{"sender": bob.APIKey, "stranger": carol.APIKey} {
		if rec := doJSON(t, router, http.MethodPost, path, key, nil); rec.Code != http.StatusNotFound {
			t.Fatalf("%s dismiss: expected 404, got %d", name, rec.Code)
		}
	}
	for i := 0; i < 2; i++ { // idempotent
		if rec := doJSON(t, router, http.MethodPost, path, alice.APIKey, nil); rec.Code != http.StatusOK {
			t.Fatalf("dismiss #%d: status %d body %s", i+1, rec.Code, rec.Body.String())
		}
	}

	rec = doJSON(t, router, http.MethodGet, "/v1/triggers?pairing_id="+strconv.FormatInt(pairingID, 10), bob.APIKey, nil)
	var list []triggerView
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list) != 1 || list[0].DismissedAt == nil || list[0].AckReceivedAt == nil {
		t.Fatalf("sender should see it dismissed (and therefore rung): %+v", list)
	}
}

func TestInviteAcceptConcurrentDifferentUsersSinglePairing(t *testing.T) {
	s, _ := newTestServer(t)
	router := s.Router()
	alice := register(t, router, "Alice", "alice-token")

	const contenders = 8
	users := make([]registerResponse, contenders)
	for i := range users {
		users[i] = register(t, router, fmt.Sprintf("User%d", i), fmt.Sprintf("token-%d", i))
	}

	// Repeat several rounds so interleaving reliably exercises the race window.
	for round := 0; round < 5; round++ {
		code := createInvite(t, router, alice.APIKey)

		start := make(chan struct{})
		codes := make([]int, contenders)
		var wg sync.WaitGroup
		for i := range users {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				rec := doJSON(t, router, http.MethodPost, "/v1/invites/accept", users[idx].APIKey, acceptInviteRequest{Code: code})
				codes[idx] = rec.Code
			}(i)
		}
		close(start)
		wg.Wait()

		created, conflicts := 0, 0
		for _, c := range codes {
			switch c {
			case http.StatusCreated:
				created++
			case http.StatusConflict:
				conflicts++
			default:
				t.Fatalf("round %d: unexpected status %d (all: %v)", round, c, codes)
			}
		}
		if created != 1 || conflicts != contenders-1 {
			t.Fatalf("round %d: expected 1 created and %d conflicts, got created=%d conflicts=%d (all: %v)",
				round, contenders-1, created, conflicts, codes)
		}

		// Clean up the single pairing before the next round.
		pairings := listPairings(t, router, alice.APIKey)
		if len(pairings) != 1 {
			t.Fatalf("round %d: expected exactly 1 pairing for Alice, got %d", round, len(pairings))
		}
		if rec := doJSON(t, router, http.MethodDelete, pairingPath(pairings[0].ID), alice.APIKey, nil); rec.Code != http.StatusNoContent {
			t.Fatalf("round %d: delete pairing: status %d", round, rec.Code)
		}
	}
}

func TestInviteAcceptConcurrentSameUserNoServerError(t *testing.T) {
	s, _ := newTestServer(t)
	router := s.Router()
	alice := register(t, router, "Alice", "alice-token")
	bob := register(t, router, "Bob", "bob-token")

	const attempts = 8
	for round := 0; round < 5; round++ {
		code := createInvite(t, router, alice.APIKey)

		start := make(chan struct{})
		codes := make([]int, attempts)
		var wg sync.WaitGroup
		for i := 0; i < attempts; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				rec := doJSON(t, router, http.MethodPost, "/v1/invites/accept", bob.APIKey, acceptInviteRequest{Code: code})
				codes[idx] = rec.Code
			}(i)
		}
		close(start)
		wg.Wait()

		created, conflicts := 0, 0
		for _, c := range codes {
			switch c {
			case http.StatusCreated:
				created++
			case http.StatusConflict:
				conflicts++
			default:
				t.Fatalf("round %d: unexpected status %d (all: %v)", round, c, codes)
			}
		}
		if created != 1 || conflicts != attempts-1 {
			t.Fatalf("round %d: expected 1 created and %d conflicts, got created=%d conflicts=%d (all: %v)",
				round, attempts-1, created, conflicts, codes)
		}

		pairings := listPairings(t, router, alice.APIKey)
		if len(pairings) != 1 {
			t.Fatalf("round %d: expected exactly 1 pairing, got %d", round, len(pairings))
		}
		if rec := doJSON(t, router, http.MethodDelete, pairingPath(pairings[0].ID), alice.APIKey, nil); rec.Code != http.StatusNoContent {
			t.Fatalf("round %d: delete pairing: status %d", round, rec.Code)
		}
	}
}

func TestInviteAcceptConcurrentMutualInvites(t *testing.T) {
	s, _ := newTestServer(t)
	router := s.Router()
	alice := register(t, router, "Alice", "alice-token")
	bob := register(t, router, "Bob", "bob-token")

	for round := 0; round < 10; round++ {
		aliceCode := createInvite(t, router, alice.APIKey)
		bobCode := createInvite(t, router, bob.APIKey)

		start := make(chan struct{})
		var bobStatus, aliceStatus int
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			bobStatus = doJSON(t, router, http.MethodPost, "/v1/invites/accept", bob.APIKey, acceptInviteRequest{Code: aliceCode}).Code
		}()
		go func() {
			defer wg.Done()
			<-start
			aliceStatus = doJSON(t, router, http.MethodPost, "/v1/invites/accept", alice.APIKey, acceptInviteRequest{Code: bobCode}).Code
		}()
		close(start)
		wg.Wait()

		if !((bobStatus == http.StatusCreated && aliceStatus == http.StatusConflict) ||
			(aliceStatus == http.StatusCreated && bobStatus == http.StatusConflict)) {
			t.Fatalf("round %d: expected one 201 and one 409, got bob=%d alice=%d", round, bobStatus, aliceStatus)
		}

		// The winning invite must be used and the losing invite must remain unused.
		aliceInv, err := s.DB.GetInvite(context.Background(), aliceCode)
		if err != nil {
			t.Fatalf("round %d: get alice invite: %v", round, err)
		}
		bobInv, err := s.DB.GetInvite(context.Background(), bobCode)
		if err != nil {
			t.Fatalf("round %d: get bob invite: %v", round, err)
		}
		if aliceInv.Used == bobInv.Used {
			t.Fatalf("round %d: expected exactly one invite consumed, got aliceInv.Used=%v bobInv.Used=%v", round, aliceInv.Used, bobInv.Used)
		}

		pairings := listPairings(t, router, alice.APIKey)
		if len(pairings) != 1 {
			t.Fatalf("round %d: expected 1 pairing, got %d", round, len(pairings))
		}
		if rec := doJSON(t, router, http.MethodDelete, pairingPath(pairings[0].ID), alice.APIKey, nil); rec.Code != http.StatusNoContent {
			t.Fatalf("round %d: delete pairing: status %d", round, rec.Code)
		}
	}
}
