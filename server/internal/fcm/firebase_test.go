package fcm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	firebase "firebase.google.com/go/v4"
	"google.golang.org/api/option"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A wake must reach a phone that rebooted and hasn't been unlocked yet: FCM
// holds a push back until the unlock unless it says direct_boot_ok.
func TestWakeIsDeliverableBeforeFirstUnlock(t *testing.T) {
	var sent struct {
		Message struct {
			Android struct {
				DirectBootOK bool `json:"direct_boot_ok"`
			} `json:"android"`
		} `json:"message"`
	}
	// Captures the request instead of talking to FCM.
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
			return nil, err
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"name":"projects/test/messages/1"}`)),
		}, nil
	})
	ctx := context.Background()
	app, err := firebase.NewApp(ctx, &firebase.Config{ProjectID: "test"},
		option.WithHTTPClient(&http.Client{Transport: transport}))
	if err != nil {
		t.Fatal(err)
	}
	client, err := app.Messaging(ctx)
	if err != nil {
		t.Fatal(err)
	}

	sender := &FirebaseSender{client: client}
	if _, err := sender.SendWakeTrigger(ctx, "token", WakeMessage{TriggerID: 1, Sealed: "c2VhbGVk"}); err != nil {
		t.Fatal(err)
	}
	if !sent.Message.Android.DirectBootOK {
		t.Error("android.direct_boot_ok = false, want true")
	}
}
