package logger

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	ColorReset   = "\033[0m"
	ColorBold    = "\033[1m"
	ColorRed     = "\033[31m"
	ColorGreen   = "\033[32m"
	ColorYellow  = "\033[33m"
	ColorBlue    = "\033[34m"
	ColorMagenta = "\033[35m"
	ColorCyan    = "\033[36m"
	ColorGray    = "\033[90m"
)

type responseRecorder struct {
	http.ResponseWriter
	statusCode   int
	bytesWritten int64
}

func (r *responseRecorder) WriteHeader(statusCode int) {
	r.statusCode = statusCode
	r.ResponseWriter.WriteHeader(statusCode)
}

func (r *responseRecorder) Write(b []byte) (int, error) {
	n, err := r.ResponseWriter.Write(b)
	r.bytesWritten += int64(n)
	return n, err
}

func FormatBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}

func methodColor(method string) string {
	switch strings.ToUpper(method) {
	case http.MethodGet:
		return ColorGreen
	case http.MethodPut:
		return ColorCyan
	case http.MethodPost:
		return ColorBlue
	case http.MethodDelete:
		return ColorRed
	case http.MethodHead:
		return ColorYellow
	default:
		return ColorMagenta
	}
}

func statusColor(status int) string {
	switch {
	case status >= 200 && status < 300:
		return ColorGreen
	case status >= 300 && status < 400:
		return ColorBlue
	case status >= 400 && status < 500:
		return ColorYellow
	default:
		return ColorRed
	}
}

func Middleware(next http.Handler, out io.Writer) http.Handler {
	if out == nil {
		out = os.Stdout
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &responseRecorder{
			ResponseWriter: w,
			statusCode:     http.StatusOK,
		}

		next.ServeHTTP(rec, r)

		duration := time.Since(start)
		timestamp := start.Format("2006-01-02 15:04:05")

		mColor := methodColor(r.Method)
		sColor := statusColor(rec.statusCode)

		// Size format: response size
		sizeFormatted := FormatBytes(rec.bytesWritten)

		fmt.Fprintf(out, "%s[%s]%s %s%-6s%s %s%3d%s %8s | %10s | %s\n",
			ColorGray, timestamp, ColorReset,
			mColor, r.Method, ColorReset,
			sColor, rec.statusCode, ColorReset,
			duration.Round(time.Microsecond),
			sizeFormatted,
			r.URL.Path,
		)
	})
}
