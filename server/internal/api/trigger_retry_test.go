package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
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

// Rejected sends skip the cooldown, so they're paced separately, or a caller
// could hammer FCM for as long as it keeps failing.
func TestRejectedSendsArePaced(t *testing.T) {
	s, sender := newTestServer(t)
	s.RateLimit.Cooldown = time.Hour
	router := s.Router()
	key, path := wakePair(t, router)

	sender.err = rejected
	for i := 0; i < 3; i++ {
		wantStatus(t, doJSON(t, router, http.MethodPost, path, key, nil), http.StatusBadGateway, "rejected send")
	}
	rec := doJSON(t, router, http.MethodPost, path, key, nil)
	wantStatus(t, rec, http.StatusTooManyRequests, "fourth in a row")
	if !strings.Contains(rec.Body.String(), "cooldown") {
		t.Fatalf("body %s, want the cooldown message", rec.Body.String())
	}
	if len(sender.sent) != 3 {
		t.Fatalf("FCM was called %d times, want 3", len(sender.sent))
	}
}

// However long someone kept pressing during an outage, one cooldown after it
// they can send again.
func TestOutageDoesNotBlockBeyondTheCooldown(t *testing.T) {
	s, sender := newTestServer(t)
	s.RateLimit.Cooldown = 30 * time.Second
	router := s.Router()
	key, path := wakePair(t, router)

	sender.err = rejected
	for i := 0; i < 25; i++ { // more than the daily cap, spread over several cooldowns
		doJSON(t, router, http.MethodPost, path, key, nil)
		passTime(t, s, 11*time.Second)
	}
	passTime(t, s, 31*time.Second)
	sender.err = nil
	wantStatus(t, doJSON(t, router, http.MethodPost, path, key, nil), http.StatusCreated, "after recovery")
}

// passTime ages every recorded wake by d.
func passTime(t *testing.T, s *Server, d time.Duration) {
	t.Helper()
	if _, err := s.DB.Exec(`UPDATE triggers SET created_at = created_at - ?`, int64(d.Seconds())); err != nil {
		t.Fatal(err)
	}
}

// An ack proves the phone rang, whatever FCM told us.
func TestAckedWakeCountsEvenIfRecordedNotSent(t *testing.T) {
	for _, tc := range []struct {
		name     string
		cooldown time.Duration
		dailyCap int
		message  string
	}{
		{"cooldown", time.Hour, 20, "cooldown"},
		{"daily cap", 0, 1, "daily"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, sender := newTestServer(t)
			s.RateLimit.Cooldown = tc.cooldown
			s.RateLimit.DailyCap = tc.dailyCap
			router := s.Router()
			alice, bob, pairingID := pairUp(t, router)
			path := pairingPath(pairingID) + "/trigger"

			sender.err = rejected
			wantStatus(t, doJSON(t, router, http.MethodPost, path, bob.APIKey, nil), http.StatusBadGateway, "rejected send")
			ack := "/v1/triggers/" + strconv.FormatInt(sender.messages[0].TriggerID, 10) + "/ack"
			wantStatus(t, doJSON(t, router, http.MethodPost, ack, alice.APIKey, nil), http.StatusOK, "ack")

			sender.err = nil
			rec := doJSON(t, router, http.MethodPost, path, bob.APIKey, nil)
			wantStatus(t, rec, http.StatusTooManyRequests, "resend")
			if !strings.Contains(rec.Body.String(), tc.message) {
				t.Fatalf("body %s, want %q", rec.Body.String(), tc.message)
			}
		})
	}
}

func TestUnregisteredSendDoesNotUseUpCooldown(t *testing.T) {
	s, sender := newTestServer(t)
	s.RateLimit.Cooldown = time.Hour
	router := s.Router()
	key, path := wakePair(t, router)

	sender.err = fmt.Errorf("%w: %w", fcm.ErrNotSent, fcm.ErrUnregistered)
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

// Requests that arrive together must not all pass the cooldown before any of
// them has been recorded.
func TestConcurrentTriggersShareOneCooldown(t *testing.T) {
	s, _ := newTestServer(t)
	s.RateLimit.Cooldown = time.Hour
	router := s.Router()
	key, path := wakePair(t, router)
	s.FCM = senderFunc(func() error { return nil })

	for round := 0; round < 20; round++ {
		if _, err := s.DB.Exec(`DELETE FROM triggers`); err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		codes := make(chan int, 8)
		var wg sync.WaitGroup
		for i := 0; i < cap(codes); i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				codes <- doJSON(t, router, http.MethodPost, path, key, nil).Code
			}()
		}
		close(start)
		wg.Wait()
		close(codes)
		sent := 0
		for c := range codes {
			if c == http.StatusCreated {
				sent++
			}
		}
		if sent != 1 {
			t.Fatalf("round %d: %d of %d simultaneous wakes were sent, want 1", round, sent, cap(codes))
		}
	}
}
