package signet

import (
	"compress/gzip"
	"mime"
	"net/http"
	"strconv"
	"strings"
)

func compressJSON(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cw := &compressWriter{ResponseWriter: w, request: r}
		defer cw.close()
		next.ServeHTTP(cw, r)
	})
}

type compressWriter struct {
	http.ResponseWriter
	request *http.Request
	decided bool
	gzip    *gzip.Writer
}

func (w *compressWriter) WriteHeader(status int) {
	if !w.decided {
		w.decided = true
		w.decide(status)
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *compressWriter) Write(p []byte) (int, error) {
	if !w.decided {
		w.WriteHeader(http.StatusOK)
	}
	if w.gzip != nil {
		return w.gzip.Write(p)
	}
	return w.ResponseWriter.Write(p)
}

func (w *compressWriter) decide(status int) {
	mediaType, _, err := mime.ParseMediaType(w.Header().Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return
	}
	w.Header().Add("Vary", "Accept-Encoding")
	if status == http.StatusNoContent || status == http.StatusNotModified ||
		w.request.Method == http.MethodHead ||
		!acceptsGzip(w.request.Header.Values("Accept-Encoding")) {
		return
	}
	w.Header().Set("Content-Encoding", "gzip")
	w.Header().Del("Content-Length")
	w.gzip = gzip.NewWriter(w.ResponseWriter)
}

func (w *compressWriter) close() {
	if w.gzip != nil {
		_ = w.gzip.Close()
	}
}

func acceptsGzip(values []string) bool {
	starSeen, starAllowed := false, false
	for _, value := range values {
		for _, entry := range strings.Split(value, ",") {
			coding, params, _ := strings.Cut(entry, ";")
			coding = strings.TrimSpace(coding)
			switch {
			case strings.EqualFold(coding, "gzip"):
				return qualityAllows(params)
			case coding == "*" && !starSeen:
				starSeen, starAllowed = true, qualityAllows(params)
			}
		}
	}
	return starAllowed
}

func qualityAllows(params string) bool {
	for _, param := range strings.Split(params, ";") {
		name, value, _ := strings.Cut(strings.TrimSpace(param), "=")
		if strings.EqualFold(strings.TrimSpace(name), "q") {
			q, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
			return err == nil && q > 0
		}
	}
	return true
}
