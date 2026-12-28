package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"wakelink/internal/fcm"
)

// rejected is what a Sender returns when FCM answered that it did not take
// the message.
var rejected = fmt.Errorf("%w: fcm unavailable", fcm.ErrNotSent)

// wakePair registers two paired users and returns bob's API key and the path
// bob posts to in order to wake alice.
func wakePair(t *testing.T, router http.Handler) (apiKey, path string) {
	t.Helper()
	_, bob, pairingID := pairUp(t, router)
	return bob.APIKey, "/v1/pairings/" + strconv.FormatInt(pairingID, 10) + "/trigger"
}

func wantStatus(t *testing.T, rec *httptest.ResponseRecorder, want int, step string) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("%s: status %d body %s, want %d", step, rec.Code, rec.Body.String(), want)
	}
}

func TestRejectedSendDoesNotUseUpCooldownOrDailyCap(t *testing.T) {
	s, sender := newTestServer(t)
	s.RateLimit.Cooldown = time.Hour
	s.RateLimit.DailyCap = 1
	router := s.Router()
	key, path := wakePair(t, router)

	sender.err = rejected
	wantStatus(t, doJSON(t, router, http.MethodPost, path, key, nil), http.StatusBadGateway, "rejected send")
	sender.err = nil
	wantStatus(t, doJSON(t, router, http.MethodPost, path, key, nil), http.StatusCreated, "immediate retry")
	wantStatus(t, doJSON(t, router, http.MethodPost, path, key, nil), http.StatusTooManyRequests, "after a delivered wake")
}

func TestRejectedSendDoesNotCountTowardsDailyCap(t *testing.T) {
	s, sender := newTestServer(t)
	s.RateLimit.Cooldown = 0
	s.RateLimit.DailyCap = 1
	router := s.Router()
	key, path := wakePair(t, router)

	sender.err = rejected
	wantStatus(t, doJSON(t, router, http.MethodPost, path, key, nil), http.StatusBadGateway, "rejected send")
	sender.err = nil
	wantStatus(t, doJSON(t, router, http.MethodPost, path, key, nil), http.StatusCreated, "retry")
}

// An error that leaves delivery unknown (a timeout, say) may have rung the
// phone, so it keeps counting against the limits.
func TestUncertainSendStillUsesUpCooldown(t *testing.T) {
	s, sender := newTestServer(t)
	s.RateLimit.Cooldown = time.Hour
	router := s.Router()
	key, path := wakePair(t, router)

	sender.err = context.DeadlineExceeded
	wantStatus(t, doJSON(t, router, http.MethodPost, path, key, nil), http.StatusBadGateway, "timed out send")
	sender.err = nil
	wantStatus(t, doJSON(t, router, http.MethodPost, path, key, nil), http.StatusTooManyRequests, "immediate retry")
}

// Rejected sends skip the cooldown, so they need a ceiling of their own or a
// caller could hammer FCM for as long as it keeps failing.
func TestRejectedSendsAreCapped(t *testing.T) {
	s, sender := newTestServer(t)
	s.RateLimit.Cooldown = time.Hour
	router := s.Router()
	key, path := wakePair(t, router)

	sender.err = rejected
	for i := 0; i < 20; i++ {
		wantStatus(t, doJSON(t, router, http.MethodPost, path, key, nil), http.StatusBadGateway, "rejected send")
	}
	wantStatus(t, doJSON(t, router, http.MethodPost, path, key, nil), http.StatusTooManyRequests, "past the ceiling")
	if len(sender.sent) != 20 {
		t.Fatalf("FCM was called %d times, want 20", len(sender.sent))
	}
}

func TestUnregisteredSendDoesNotUseUpCooldown(t *testing.T) {
	s, sender := newTestServer(t)
	s.RateLimit.Cooldown = time.Hour
	router := s.Router()
	key, path := wakePair(t, router)

	sender.err = fmt.Errorf("%w: gone", fcm.ErrUnregistered)
	wantStatus(t, doJSON(t, router, http.MethodPost, path, key, nil), http.StatusUnprocessableEntity, "dead token")
	// The token was cleared, so the answer stays "not registered", not "too soon".
	wantStatus(t, doJSON(t, router, http.MethodPost, path, key, nil), http.StatusUnprocessableEntity, "again")
}

type senderFunc func() error

func (f senderFunc) SendWakeTrigger(context.Context, string, fcm.WakeMessage) (string, error) {
	return "", f()
}

// The app may give up while the server is still handling the failure; the
// outcome must be recorded anyway.
func TestRejectedSendIsRecordedAfterCallerGoesAway(t *testing.T) {
	s, sender := newTestServer(t)
	s.RateLimit.Cooldown = time.Hour
	router := s.Router()
	key, path := wakePair(t, router)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.FCM = senderFunc(func() error { cancel(); return rejected })
	req := httptest.NewRequest(http.MethodPost, path, nil).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+key)
	router.ServeHTTP(httptest.NewRecorder(), req)

	s.FCM = sender
	wantStatus(t, doJSON(t, router, http.MethodPost, path, key, nil), http.StatusCreated, "retry")
}

// If the failure can't be written down, the attempt keeps counting.
func TestUnrecordedFailureStillUsesUpCooldown(t *testing.T) {
	s, sender := newTestServer(t)
	s.RateLimit.Cooldown = time.Hour
	router := s.Router()
	key, path := wakePair(t, router)
	if _, err := s.DB.Exec(`CREATE TRIGGER no_update BEFORE UPDATE ON triggers BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}

	sender.err = rejected
	wantStatus(t, doJSON(t, router, http.MethodPost, path, key, nil), http.StatusBadGateway, "rejected send")
	sender.err = nil
	wantStatus(t, doJSON(t, router, http.MethodPost, path, key, nil), http.StatusTooManyRequests, "immediate retry")
}
