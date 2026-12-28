package fcm

import (
	"errors"
	"fmt"
	"net/http"

	"firebase.google.com/go/v4/errorutils"
)

// ErrNotSent is returned (wrapped) by a Sender when the provider answered
// that it did not accept the message, so nothing will ring. Errors that
// leave this unknown (timeouts, dropped connections, gateway errors) must
// not be wrapped in it.
var ErrNotSent = errors.New("fcm: message was not accepted")

// markNotSent wraps err in ErrNotSent if FCM itself refused the message:
// any 4xx, or the 500 and 503 it asks callers to resend after.
func markNotSent(err error) error {
	resp := errorutils.HTTPResponse(err)
	if resp == nil {
		return err
	}
	if (resp.StatusCode >= 400 && resp.StatusCode < 500) ||
		resp.StatusCode == http.StatusInternalServerError ||
		resp.StatusCode == http.StatusServiceUnavailable {
		return fmt.Errorf("%w: %w", ErrNotSent, err)
	}
	return err
}
