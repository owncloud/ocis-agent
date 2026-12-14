package ocisclient

import (
	"errors"
	"fmt"
	"net/url"
)

// Sentinels. Test for them with errors.Is; the concrete error is usually a
// *StatusError that also carries the method, path and status.
var (
	ErrUnauthorized = errors.New("ocisclient: unauthorized")
	ErrForbidden    = errors.New("ocisclient: forbidden")
	ErrNotFound     = errors.New("ocisclient: not found")
	ErrPrecondition = errors.New("ocisclient: precondition failed")
	// ErrTooEarly: oCIS still postprocesses a fresh upload (425 to a GET)
	// after the client waited a few seconds for it.
	ErrTooEarly    = errors.New("ocisclient: file still being processed")
	ErrExists      = errors.New("ocisclient: already exists")
	ErrNotDir      = errors.New("ocisclient: not a directory")
	ErrTooLarge    = errors.New("ocisclient: response too large")
	ErrInvalidPath = errors.New("ocisclient: invalid path")
	// ErrMalformed: oCIS sent a response that cannot be trusted or parsed,
	// such as a PROPFIND href with a control character or outside the space.
	ErrMalformed       = errors.New("ocisclient: malformed response")
	ErrNoCredentials   = errors.New("ocisclient: missing credentials")
	ErrNoPersonalDrive = errors.New("ocisclient: no personal drive")
	// ErrInvalid: an argument other than a path is unusable (for example
	// RestoreVersion's missing expected ETag). Nothing was sent.
	ErrInvalid = errors.New("ocisclient: invalid argument")
	// ErrOutcomeUnknown: RestoreVersion's COPY or RestoreTrash's MOVE may
	// have reached oCIS, but no definite answer came back (a dropped
	// connection, a timeout, a lost response, a 5xx other than the measured
	// 500 of an unknown version key). The restore may or may not have
	// happened: reconcile with Stat and ListVersions (version) or a Stat of
	// the destination (trash). It wraps only a cancelled or expired context
	// besides itself.
	ErrOutcomeUnknown = errors.New("ocisclient: outcome unknown")
	// ErrNoParent: RestoreTrash's destination folder does not exist (409).
	// It is not ErrNotFound, which means the trash key is gone.
	ErrNoParent = errors.New("ocisclient: parent folder missing")
	// ErrRestoreUnconfirmed: RestoreVersion's COPY definitely succeeded, but
	// afterwards the requested path does not hold the file (it moved or was
	// replaced meanwhile) or the confirming stat failed. The version was restored onto the
	// file the id names, wherever it is now: treat the outcome as unknown.
	// It wraps no other sentinel; callers check it before any other.
	ErrRestoreUnconfirmed = errors.New("ocisclient: restored, but the file is no longer confirmed at that path")
	ErrStreamClosed       = errors.New("ocisclient: event stream closed by the server")
	ErrIdleTimeout        = errors.New("ocisclient: event stream idle timeout")
)

// StatusError is an unexpected HTTP status. Path is the URL path only: query
// strings can carry token hashes and are never recorded. The response body is
// never recorded either.
type StatusError struct {
	Method string
	Path   string
	Status int
	kind   error
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("ocisclient: %s %s: status %d", e.Method, e.Path, e.Status)
}

// Is makes errors.Is(err, ErrNotFound) and friends work.
func (e *StatusError) Is(target error) bool { return e.kind != nil && target == e.kind }

// statusError builds a StatusError. kind overrides the default mapping
// (401, 403 and 404 map to their sentinels); callers pass it where a status
// means something specific for the method, for example 412 on MOVE.
func statusError(method, path string, status int, kind error) *StatusError {
	if kind == nil {
		switch status {
		case 401:
			kind = ErrUnauthorized
		case 403:
			kind = ErrForbidden
		case 404:
			kind = ErrNotFound
		}
	}
	return &StatusError{Method: method, Path: path, Status: status, kind: kind}
}

// transportError wraps a failure of the HTTP round trip. net/http errors embed
// the full URL including the query string, so only the inner error is kept.
func transportError(method, path string, err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return fmt.Errorf("ocisclient: %s %s: %w", method, path, err)
}
