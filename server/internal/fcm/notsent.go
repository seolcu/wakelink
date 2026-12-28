package fcm

import (
	"errors"
	"fmt"
	"net/http"
)

// ErrNotSent is returned (wrapped) by a Sender when the provider answered
// every attempt by refusing the message, so nothing will ring. It must not be
// used when any attempt's outcome is unknown (no response, a gateway error).
var ErrNotSent = errors.New("fcm: message was not accepted")

// attempts tallies the HTTP requests behind one send. The Admin SDK retries
// on its own and reports only how the last one ended (or just "deadline
// exceeded" if time ran out while it waited to retry), which isn't enough to
// know whether an earlier one got through.
type attempts struct{ total, refused int }

type attemptsKey struct{}

// recordingTransport fills in the attempts carried by a request's context.
type recordingTransport struct{ base http.RoundTripper }

func (t recordingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(r)
	if a, ok := r.Context().Value(attemptsKey{}).(*attempts); ok {
		a.total++
		if err == nil && isRefusal(resp.StatusCode) {
			a.refused++
		}
	}
	return resp, err
}

// isRefusal reports whether status says FCM did not take the message: any
// 4xx, or the 500 and 503 it asks callers to resend after.
func isRefusal(status int) bool {
	return (status >= 400 && status < 500) ||
		status == http.StatusInternalServerError ||
		status == http.StatusServiceUnavailable
}

// markNotSent wraps err in ErrNotSent if every attempt was refused.
func (a *attempts) markNotSent(err error) error {
	if err == nil || a.total == 0 || a.refused != a.total {
		return err
	}
	return fmt.Errorf("%w: %w", ErrNotSent, err)
}
