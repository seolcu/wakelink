package fcm

import (
	"context"
	"fmt"
	"strconv"
	"time"

	firebase "firebase.google.com/go/v4"
	"firebase.google.com/go/v4/messaging"
	"google.golang.org/api/option"
	transport "google.golang.org/api/transport/http"
)

// FirebaseSender sends real pushes through the Firebase Admin SDK. The
// service account credentials it's constructed with determine which
// Firebase project's device tokens it can reach -- see docs/self-hosting.md
// for why this matters for anyone forking this project.
type FirebaseSender struct {
	client *messaging.Client
}

// firebaseScopes is the Admin SDK's own default list, which it doesn't export.
var firebaseScopes = []string{
	"https://www.googleapis.com/auth/cloud-platform",
	"https://www.googleapis.com/auth/datastore",
	"https://www.googleapis.com/auth/devstorage.full_control",
	"https://www.googleapis.com/auth/firebase",
	"https://www.googleapis.com/auth/identitytoolkit",
	"https://www.googleapis.com/auth/userinfo.email",
}

func NewFirebaseSender(ctx context.Context, serviceAccountPath string) (*FirebaseSender, error) {
	credentials := option.WithCredentialsFile(serviceAccountPath)
	// The same authenticated client the SDK would build for itself, with
	// every attempt recorded (see attempts).
	httpClient, _, err := transport.NewClient(ctx, option.WithScopes(firebaseScopes...), credentials)
	if err != nil {
		return nil, fmt.Errorf("init firebase transport: %w", err)
	}
	httpClient.Transport = recordingTransport{httpClient.Transport}
	app, err := firebase.NewApp(ctx, nil, credentials, option.WithHTTPClient(httpClient))
	if err != nil {
		return nil, fmt.Errorf("init firebase app: %w", err)
	}
	client, err := app.Messaging(ctx)
	if err != nil {
		return nil, fmt.Errorf("init messaging client: %w", err)
	}
	return &FirebaseSender{client: client}, nil
}

// wakeTTL is how long FCM keeps trying to deliver a wake to a phone that's
// off or offline. The app also refuses to ring for a push older than this
// (WakeFirebaseMessagingService.MAX_WAKE_AGE_MS), so keep the two in step.
var wakeTTL = 10 * time.Minute

func (s *FirebaseSender) SendWakeTrigger(ctx context.Context, token string, wake WakeMessage) (string, error) {
	tried := &attempts{}
	ctx = context.WithValue(ctx, attemptsKey{}, tried)
	data := map[string]string{
		"type":       "wake_alarm",
		"trigger_id": strconv.FormatInt(wake.TriggerID, 10),
	}
	if wake.Sealed != "" {
		// Google relays this push, so keep everything identifying sealed.
		data["sealed"] = wake.Sealed
	} else {
		data["from_display_name"] = wake.FromDisplayName
	}
	if wake.Sound != "" {
		data["sound"] = wake.Sound
	}
	if wake.Image != "" {
		data["image"] = wake.Image
	}
	msg := &messaging.Message{
		Token: token,
		// Data-only: no "notification" payload. The receiver app must be
		// the one deciding how to alert (STREAM_ALARM + full-screen intent),
		// not the OS's default notification tray display, or the whole
		// point of bypassing silent/DND is defeated.
		Data: data,
		Android: &messaging.AndroidConfig{
			Priority: "high",
			// A wake is only useful now. Without a TTL, FCM keeps the push
			// for up to four weeks and delivers it whenever the phone comes
			// back (switched off, flat battery), ringing hours too late.
			TTL: &wakeTTL,
		},
	}
	id, err := s.client.Send(ctx, msg)
	if err != nil && (messaging.IsUnregistered(err) || messaging.IsSenderIDMismatch(err)) {
		return "", tried.markNotSent(fmt.Errorf("%w: %v", ErrUnregistered, err))
	}
	return id, tried.markNotSent(err)
}
