package pluginmanager

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"syscall"

	"github.com/coder/websocket"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/plugins"
)

// Retain runtime diagnostics and the underlying transport cause, not URLs,
// credentials, raw OneBot responses or arbitrary third-party error strings.
func startupDiagnosticDetail(err error) string {
	var wasm *plugins.WASMFailure
	var errno syscall.Errno
	var dns *net.DNSError
	var netErr net.Error
	var tlsHeader tls.RecordHeaderError
	var unknownCA x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var certificate x509.CertificateInvalidError
	var syntax *json.SyntaxError
	var guestSyntax *jsjson.SyntaxError
	var closed websocket.CloseError
	var startup *StartupError
	switch {
	case errors.As(err, &wasm):
		return wasm.DiagnosticDetail()
	case errors.Is(err, context.Canceled):
		return context.Canceled.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded.Error()
	case errors.As(err, &dns):
		if dns.IsTimeout {
			return "DNS lookup timed out"
		}
		if dns.IsNotFound {
			return "DNS name not found"
		}
		return "DNS lookup failed"
	case errors.As(err, &errno):
		return errno.Error()
	case errors.As(err, &tlsHeader):
		return "Invalid TLS record header (check the endpoint scheme)"
	case errors.As(err, &unknownCA):
		return "TLS certificate signed by unknown authority"
	case errors.As(err, &hostname):
		return "TLS certificate hostname mismatch"
	case errors.As(err, &certificate):
		return fmt.Sprintf("TLS certificate invalid (reason %d)", certificate.Reason)
	case errors.As(err, &netErr) && netErr.Timeout():
		return "Network operation timed out"
	case errors.As(err, &closed):
		return fmt.Sprintf("WebSocket closed with status %d", closed.Code)
	case errors.Is(err, io.ErrUnexpectedEOF):
		return io.ErrUnexpectedEOF.Error()
	case errors.Is(err, io.EOF):
		return io.EOF.Error()
	case errors.As(err, &syntax):
		return fmt.Sprintf("Invalid JSON at byte %d", syntax.Offset)
	case errors.As(err, &guestSyntax):
		return guestSyntax.Error()
	case errors.As(err, &startup) && startup.HTTPStatus != 0:
		if startup.Code == "connection_failed" && startup.HTTPStatus == http.StatusSwitchingProtocols {
			return "WebSocket upgrade rejected after HTTP 101"
		}
		return fmt.Sprintf("HTTP %d %s", startup.HTTPStatus, http.StatusText(startup.HTTPStatus))
	}
	return ""
}
