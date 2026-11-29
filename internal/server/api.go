package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"sweepy/internal/notes"
)

const (
	contentType     = "application/octet-stream"
	containerHeader = "SWPY\x01"
	healthInterval  = time.Second
)

var ttlPattern = regexp.MustCompile(`^[1-9][0-9]{0,11}$`)

type api struct {
	Options
	uploads chan struct{} // holds one value per upload in progress

	healthMu  sync.Mutex
	healthAt  time.Time
	healthErr error
}

func newAPI(opt Options) *api {
	if opt.timeouts == (timeouts{}) {
		opt.timeouts = defaultTimeouts
	}
	return &api{Options: opt, uploads: make(chan struct{}, opt.MaxUploads)}
}

// internalOnly protects the whole internal listener. The network check is the second line
// after the listener itself; the Host check stops DNS rebinding.
func (a *api) internalOnly(next *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			if !contains(a.CreateNetworks, clientAddr(r, a.TrustedProxies)) {
				forbid(w, "network")
				return
			}
			if !sameHost(r.Host, a.CreateBaseURL.Scheme, a.CreateBaseURL.Host) {
				forbid(w, "host")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// sameHost compares a Host header with a host that config has normalized.
func sameHost(got, scheme, want string) bool {
	port := ":443"
	if scheme == "http" {
		port = ":80"
	}
	return strings.TrimSuffix(strings.ToLower(got), port) == want
}

// sameOrigin allows only requests of the creation page itself.
//
// Sec-Fetch-Site cannot be set by a page. "Origin: null" is accepted only together with it:
// with Referrer-Policy: no-referrer some requests of the own page carry it.
func (a *api) sameOrigin(r *http.Request) bool {
	site, siteOK := single(r, "Sec-Fetch-Site")
	if (siteOK || len(r.Header.Values("Sec-Fetch-Site")) > 0) && site != "same-origin" {
		return false
	}
	origin, _ := single(r, "Origin")
	return origin == a.CreateBaseURL.String() || origin == "null" && siteOK
}

func (a *api) health(w http.ResponseWriter, r *http.Request) {
	// One check per second serves everyone, so the route cannot be used to load the database.
	a.healthMu.Lock()
	if time.Since(a.healthAt) >= healthInterval {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Second)
		a.healthErr = a.Notes.Check(ctx)
		cancel()
		a.healthAt = time.Now()
		if a.healthErr != nil {
			slog.Error("health check failed", "error", a.healthErr.Error())
		}
	}
	err := a.healthErr
	a.healthMu.Unlock()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "temporarily_unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (a *api) config(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, struct {
		PublicBaseURL string `json:"public_base_url"`
		DefaultTTL    int64  `json:"default_ttl"`
	}{a.PublicBaseURL.String(), a.DefaultTTL})
}

func (a *api) create(limit *limiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.sameOrigin(r) {
			forbid(w, "origin")
			return
		}
		if !a.allow(w, r, limit) {
			return
		}
		n, ok := newNote(w, r)
		if !ok {
			return
		}
		select {
		case a.uploads <- struct{}{}:
			defer func() { <-a.uploads }()
		default:
			tooMany(w, 5*time.Second, "uploads")
			return
		}

		rc := http.NewResponseController(w)
		end := time.Now().Add(a.timeouts.upload)
		_ = rc.SetWriteDeadline(end.Add(a.timeouts.request))
		body := &uploadBody{src: r.Body, rc: rc, stall: a.timeouts.uploadStall, end: end}
		n.Body = body
		st, created, err := a.Notes.Create(r.Context(), n)
		if body.err == nil {
			// Closing the connection on a client that is still sending would hide the answer.
			_, _ = io.Copy(io.Discard, body)
		} else {
			w.Header().Set("Connection", "close")
		}
		setDeadlines(rc, time.Now().Add(a.timeouts.request))

		var netErr net.Error
		switch {
		case err == nil && created:
			writeJSON(w, http.StatusCreated, jsonStatus(st))
		case err == nil:
			writeJSON(w, http.StatusOK, jsonStatus(st))
		case errors.Is(err, notes.ErrStorageFull):
			writeError(w, http.StatusInsufficientStorage, "storage_full")
		case errors.Is(err, notes.ErrConflict):
			writeError(w, http.StatusConflict, "conflict")
		case errors.Is(err, notes.ErrInvalidTTL):
			writeError(w, http.StatusUnprocessableEntity, "invalid_ttl")
		case errors.Is(err, notes.ErrInvalid), errors.Is(err, notes.ErrIncomplete), errors.Is(err, errHeader):
			writeError(w, http.StatusBadRequest, "invalid_request")
		case errors.As(body.err, &netErr) && netErr.Timeout():
			setReason(w, "upload timeout")
			writeError(w, http.StatusRequestTimeout, "timeout")
		case body.err != nil:
			setReason(w, "upload aborted")
			writeError(w, http.StatusBadRequest, "invalid_request")
		default:
			internalError(w, r, err)
		}
	}
}

// newNote checks everything that can be checked before the body is read.
func newNote(w http.ResponseWriter, r *http.Request) (n notes.NewNote, ok bool) {
	id, idOK := decodeID(r.PathValue("id"))
	readHash, readOK := decode32(single(r, "Sweepy-Read-Hash"))
	manageHash, manageOK := decode32(single(r, "Sweepy-Manage-Hash"))
	ttl, ttlOK := single(r, "Sweepy-TTL")
	mediaType, _ := single(r, "Content-Type")
	switch {
	case mediaType != contentType:
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type")
	case r.ContentLength < 0 || r.Header.Get("Content-Length") == "":
		writeError(w, http.StatusLengthRequired, "length_required")
	case r.ContentLength > notes.MaxContainerSize:
		writeError(w, http.StatusRequestEntityTooLarge, "too_large")
	case r.ContentLength < notes.MinContainerSize, !idOK, !readOK, !manageOK, readHash == manageHash:
		writeError(w, http.StatusBadRequest, "invalid_request")
	case !ttlOK || !ttlPattern.MatchString(ttl):
		writeError(w, http.StatusUnprocessableEntity, "invalid_ttl")
	default:
		seconds, err := strconv.ParseInt(ttl, 10, 64)
		if err != nil {
			panic(err) // excluded by the pattern
		}
		return notes.NewNote{ID: id, ReadHash: readHash, ManageHash: manageHash, TTL: seconds, Size: r.ContentLength}, true
	}
	return notes.NewNote{}, false
}

var errHeader = errors.New("unknown container format")

// uploadBody checks the container header and gives the client time while it makes progress.
type uploadBody struct {
	src   io.Reader
	rc    *http.ResponseController
	stall time.Duration
	end   time.Time

	header int // bytes of the header checked so far
	err    error
}

func (b *uploadBody) Read(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	_ = b.rc.SetReadDeadline(earlier(time.Now().Add(b.stall), b.end))
	n, err := b.src.Read(p)
	if rest := containerHeader[b.header:]; rest != "" {
		check := min(n, len(rest))
		if string(p[:check]) != rest[:check] {
			b.err = errHeader
			return 0, b.err
		}
		b.header += check
	}
	switch {
	case err == io.EOF: //nolint:errorlint // io.Reader contract
		// The server goes on reading to notice a disconnect. A timeout there would cancel
		// the creation while the received content is being stored.
		_ = b.rc.SetReadDeadline(time.Time{})
	case err != nil:
		b.err = err
	}
	return n, err
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

type noteHandler func(w http.ResponseWriter, r *http.Request, id notes.ID, token notes.Token)

// public checks what all public methods have in common.
func (a *api) public(limit *limiter, next noteHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.allow(w, r, limit) {
			return
		}
		// The server would wait for the body before answering, which is too late for a read.
		if r.ContentLength != 0 {
			w.Header().Set("Connection", "close")
			writeError(w, http.StatusBadRequest, "invalid_request")
			return
		}
		id, idOK := decodeID(r.PathValue("id"))
		token, tokenOK := bearer(r)
		if !idOK || !tokenOK {
			writeError(w, http.StatusNotFound, "unavailable")
			return
		}
		next(w, r, id, token)
	}
}

func (a *api) status(w http.ResponseWriter, r *http.Request, id notes.ID, token notes.Token) {
	ctx, cancel := context.WithTimeout(r.Context(), a.timeouts.storage)
	defer cancel()
	st, err := a.Notes.Status(ctx, id, token)
	if err != nil {
		noteError(w, r, err, 0)
		return
	}
	writeJSON(w, http.StatusOK, jsonStatus(st))
}

func (a *api) revoke(w http.ResponseWriter, r *http.Request, id notes.ID, token notes.Token) {
	// A revocation that was requested must not depend on the client staying connected.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), a.timeouts.storage)
	defer cancel()
	st, err := a.Notes.Revoke(ctx, id, token)
	if err != nil {
		noteError(w, r, err, http.StatusConflict)
		return
	}
	writeJSON(w, http.StatusOK, jsonStatus(st))
}

func (a *api) read(w http.ResponseWriter, r *http.Request, id notes.ID, token notes.Token) {
	// A client that has already left does not consume the note.
	ctx, cancel := context.WithTimeout(r.Context(), a.timeouts.storage)
	d, err := a.Notes.Read(ctx, id, token)
	cancel()
	if err != nil {
		noteError(w, r, err, http.StatusGone)
		return
	}
	// The note is issued. Whatever happens now, it cannot be delivered again.
	defer d.Content.Close()
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Content-Length", strconv.FormatInt(d.Size, 10))
	h.Set("X-Accel-Buffering", "no") // nginx must not keep a copy on its disk
	if err := a.deliver(w, d.Content); err != nil {
		setReason(w, "delivery aborted")
		panic(http.ErrAbortHandler) // the client must not take a part for the whole
	}
}

// deliver restarts the stall limit with every chunk the connection accepts.
func (a *api) deliver(w http.ResponseWriter, src io.Reader) error {
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})
	end := time.Now().Add(a.timeouts.delivery)
	buf := make([]byte, 64<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			_ = rc.SetWriteDeadline(earlier(time.Now().Add(a.timeouts.deliveryStall), end))
			if _, err := w.Write(buf[:n]); err != nil {
				return err
			}
		}
		if err == io.EOF { //nolint:errorlint // io.Reader contract
			return nil
		}
		if err != nil {
			slog.Error("content cannot be read", "error", err.Error())
			return err
		}
	}
}

// noteError answers for the public methods. ended is the code for notes that have ended.
func noteError(w http.ResponseWriter, r *http.Request, err error, ended int) {
	var e *notes.EndedError
	switch {
	case errors.Is(err, notes.ErrUnavailable):
		writeError(w, http.StatusNotFound, "unavailable")
	case errors.As(err, &e) && ended != 0:
		st := jsonStatus(e.Status)
		writeJSON(w, ended, errorBody{"ended", &st})
	case errors.Is(err, notes.ErrContent):
		writeError(w, http.StatusServiceUnavailable, "temporarily_unavailable")
	default:
		internalError(w, r, err)
	}
}

func internalError(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		setReason(w, "client left")
	} else {
		slog.Error("request failed", "error", err.Error())
	}
	writeError(w, http.StatusInternalServerError, "internal")
}

func forbid(w http.ResponseWriter, reason string) {
	setReason(w, reason)
	writeError(w, http.StatusForbidden, "forbidden")
}

// allow applies the rate limit. Clients a proxy does not name share the allowance of the proxy.
func (a *api) allow(w http.ResponseWriter, r *http.Request, limit *limiter) bool {
	client := clientAddr(r, a.TrustedProxies)
	if client == (netip.Addr{}) {
		client = peerAddr(r)
	}
	ok, wait := limit.allow(client)
	if !ok {
		tooMany(w, wait, "rate")
	}
	return ok
}

func tooMany(w http.ResponseWriter, wait time.Duration, reason string) {
	setReason(w, reason)
	w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(wait.Seconds())))))
	writeError(w, http.StatusTooManyRequests, "rate_limited")
}

type statusBody struct {
	State      notes.State `json:"state"`
	ServerTime int64       `json:"server_time"`
	ExpiresAt  int64       `json:"expires_at"`
	EndedAt    *int64      `json:"ended_at"`
}

type errorBody struct {
	Error  string      `json:"error"`
	Status *statusBody `json:"status,omitempty"`
}

func jsonStatus(st notes.Status) statusBody {
	b := statusBody{State: st.State, ServerTime: st.ServerTime.Unix(), ExpiresAt: st.ExpiresAt.Unix()}
	if st.EndedAt != nil {
		ended := st.EndedAt.Unix()
		b.EndedAt = &ended
	}
	return b
}

func writeError(w http.ResponseWriter, code int, name string) {
	writeJSON(w, code, errorBody{Error: name})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(v); err != nil {
		panic(err) // only plain structs are passed
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(buf.Bytes())
}

// single returns a header that must be present exactly once.
func single(r *http.Request, name string) (string, bool) {
	values := r.Header.Values(name)
	if len(values) != 1 {
		return "", false
	}
	return values[0], true
}

func bearer(r *http.Request) (notes.Token, bool) {
	value, ok := single(r, "Authorization")
	text, prefixed := strings.CutPrefix(value, "Bearer ")
	b, valid := decode32(text, ok && prefixed)
	return notes.Token(b), valid
}

func decodeID(s string) (notes.ID, bool) {
	b, ok := decode(s, len(notes.ID{}))
	if !ok {
		return notes.ID{}, false
	}
	return notes.ID(b), true
}

func decode32(s string, ok bool) (b [32]byte, _ bool) {
	if !ok {
		return b, false
	}
	raw, ok := decode(s, len(b))
	if !ok {
		return b, false
	}
	return [32]byte(raw), true
}

// decode is strict: the decoder itself would skip line breaks.
func decode(s string, size int) ([]byte, bool) {
	if len(s) != base64.RawURLEncoding.EncodedLen(size) {
		return nil, false
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(s)
	return b, err == nil && len(b) == size
}

func encode(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }
