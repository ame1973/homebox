package httpapi

import (
	"net/http"
	"strconv"
)

// Share a process-wide slot across original delivery and multipart processing.
// Finish work synchronously: cancellation alone does not release image buffers.
var imageSlot = make(chan struct{}, 1)

func withImageSlot(w http.ResponseWriter, requestID string, work func()) {
	select {
	case imageSlot <- struct{}{}:
		defer func() { <-imageSlot }()
		work()
	default:
		writeError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Image processing is busy. Retry explicitly later.", requestID)
	}
}

func (a *authAPI) serveOriginal(w http.ResponseWriter, r *http.Request, requestID, token, id string) {
	withImageSlot(w, requestID, func() {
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
	})
}
