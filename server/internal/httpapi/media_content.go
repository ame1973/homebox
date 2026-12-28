package httpapi

import (
	"net/http"
	"strconv"
)

// Bound the whole verified buffer lifetime, including slow clients. Never
// queue more image buffers behind a decode or a blocked socket.
var originalSlot = make(chan struct{}, 1)

func (a *authAPI) serveOriginal(w http.ResponseWriter, r *http.Request, requestID, token, id string) {
	select {
	case originalSlot <- struct{}{}:
		defer func() { <-originalSlot }()
	default:
		writeError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Image delivery is busy. Retry explicitly later.", requestID)
		return
	}
	image, raw, err := a.media.ReadOriginal(r.Context(), token, id)
	if err != nil {
		writeMediaError(w, err, requestID)
		return
	}
	if r.Context().Err() != nil {
		return
	}
	w.Header().Set("Content-Type", image.MIMEType)
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.Header().Set("ETag", strconv.Quote(strconv.FormatInt(image.Revision, 10)))
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	_, _ = w.Write(raw)
}
