package fcm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	firebase "firebase.google.com/go/v4"
	"google.golang.org/api/option"
)

type fakeTransport func(*http.Request) (*http.Response, error)

func (f fakeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// send runs one wake through the real Admin SDK against a fake network.
func send(t *testing.T, ctx context.Context, transport fakeTransport) error {
	t.Helper()
	app, err := firebase.NewApp(ctx, &firebase.Config{ProjectID: "test"},
		option.WithHTTPClient(&http.Client{Transport: recordingTransport{transport}}))
	if err != nil {
		t.Fatal(err)
	}
	client, err := app.Messaging(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = (&FirebaseSender{client: client}).SendWakeTrigger(ctx, "token", WakeMessage{TriggerID: 1})
	return err
}

func TestOnlyARefusalFromFCMMeansNotSent(t *testing.T) {
	for status, notSent := range map[int]bool{
		400: true, 401: true, 403: true, 429: true, 500: true, 503: true,
		502: false, 504: false,
	} {
		err := send(t, context.Background(), func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: status,
				// Longer than the SDK is willing to wait, so it doesn't retry.
				Header: http.Header{"Retry-After": []string{"3600"}},
				Body:   io.NopCloser(strings.NewReader(`{}`)),
			}, nil
		})
		if err == nil || errors.Is(err, ErrNotSent) != notSent {
			t.Errorf("status %d: err %v, want ErrNotSent = %t", status, err, notSent)
		}
	}
}

func TestLostConnectionIsNotKnownToBeUnsent(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := send(t, ctx, func(*http.Request) (*http.Response, error) {
		cancel() // stop the SDK from retrying
		return nil, io.ErrUnexpectedEOF
	})
	if err == nil || errors.Is(err, ErrNotSent) {
		t.Fatalf("err %v, want an error that is not ErrNotSent", err)
	}
}
