package fcm

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// senderAgainst builds the sender exactly as production does, from a made-up
// service account, with every connection going to a local server that plays
// both Google's token endpoint and FCM.
func senderAgainst(t *testing.T, fcm http.HandlerFunc) *FirebaseSender {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"access_token":"test-token","token_type":"Bearer","expires_in":3600}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer test-token" || !strings.Contains(r.URL.Path, "/projects/test-project/") {
			t.Errorf("FCM request to %s with authorization %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		io.Copy(io.Discard, r.Body)
		fcm(w, r)
	}))
	t.Cleanup(server.Close)

	original := http.DefaultTransport
	local := original.(*http.Transport).Clone()
	local.Proxy = nil
	local.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	local.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	http.DefaultTransport = local
	t.Cleanup(func() { http.DefaultTransport = original })

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	account, err := json.Marshal(map[string]string{
		"type":         "service_account",
		"project_id":   "test-project",
		"client_email": "test@test-project.iam.gserviceaccount.com",
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"token_uri":    "https://oauth2.invalid/token",
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "service-account.json")
	if err := os.WriteFile(path, account, 0o600); err != nil {
		t.Fatal(err)
	}
	sender, err := NewFirebaseSender(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	return sender
}

func TestRetriedSendIsNotSentOnlyIfEveryAttemptWasRefused(t *testing.T) {
	unavailable := func(w http.ResponseWriter, retryAfter string) {
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	hang := func(r *http.Request) { <-r.Context().Done() }
	drop := func() { panic(http.ErrAbortHandler) }

	for _, tc := range []struct {
		name    string
		respond func(attempt int, w http.ResponseWriter, r *http.Request)
		notSent bool
	}{
		{"time runs out waiting to retry a 503", func(_ int, w http.ResponseWriter, _ *http.Request) {
			unavailable(w, "60")
		}, true},
		{"time runs out during the SDK's own backoff", func(_ int, w http.ResponseWriter, _ *http.Request) {
			unavailable(w, "")
		}, true},
		{"a retry is still unanswered when time runs out", func(n int, w http.ResponseWriter, r *http.Request) {
			if n > 1 {
				hang(r)
				return
			}
			unavailable(w, "")
		}, false},
		{"a response is lost and the retry is refused", func(n int, w http.ResponseWriter, _ *http.Request) {
			if n == 1 {
				drop()
			}
			unavailable(w, "3600")
		}, false},
		{"a gateway error", func(_ int, w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempt := 0
			sender := senderAgainst(t, func(w http.ResponseWriter, r *http.Request) {
				attempt++
				tc.respond(attempt, w, r)
			})
			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer cancel()
			_, err := sender.SendWakeTrigger(ctx, "token", WakeMessage{TriggerID: 1})
			if err == nil || errors.Is(err, ErrNotSent) != tc.notSent {
				t.Fatalf("after %d attempts: err %v, want ErrNotSent = %t", attempt, err, tc.notSent)
			}
		})
	}
}

func TestSendThroughTheProductionClient(t *testing.T) {
	sender := senderAgainst(t, func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"name":"projects/test-project/messages/1"}`)
	})
	id, err := sender.SendWakeTrigger(context.Background(), "token", WakeMessage{TriggerID: 1})
	if err != nil || id != "projects/test-project/messages/1" {
		t.Fatalf("id %q, err %v", id, err)
	}
}

func TestDeadTokenIsBothUnregisteredAndNotSent(t *testing.T) {
	sender := senderAgainst(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"error":{"status":"NOT_FOUND","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"UNREGISTERED"}]}}`)
	})
	_, err := sender.SendWakeTrigger(context.Background(), "token", WakeMessage{TriggerID: 1})
	if !errors.Is(err, ErrUnregistered) || !errors.Is(err, ErrNotSent) {
		t.Fatalf("err %v, want both ErrUnregistered and ErrNotSent", err)
	}
}
