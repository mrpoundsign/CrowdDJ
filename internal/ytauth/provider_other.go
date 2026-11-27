//go:build !windows

package ytauth

import (
	"context"
	"net/http"
	"time"

	"github.com/mrpoundsign/CrowdDJ/internal/secrets"
)

type stubSessionProvider struct {
	store *baseStore
}

// NewSessionProvider returns a platform-appropriate YouTube SessionProvider.
func NewSessionProvider(store secrets.Store) SessionProvider {
	return &stubSessionProvider{
		store: newBaseStore(store),
	}
}

func (p *stubSessionProvider) Status() SessionStatus {
	return p.store.status(false, "WebView sign-in is not yet implemented on this OS (cookies in keyring still work if present)")
}

func (p *stubSessionProvider) SignIn(_ context.Context) error {
	return ErrUnsupportedPlatform
}

func (p *stubSessionProvider) Refresh(_ context.Context) error {
	return ErrUnsupportedPlatform
}

func (p *stubSessionProvider) SignOut(_ context.Context) error {
	return p.store.clear()
}

func (p *stubSessionProvider) Cookies(_ context.Context) ([]*http.Cookie, error) {
	return p.store.cookies(), nil
}

func (p *stubSessionProvider) AuthHeaders(origin string) http.Header {
	return BuildAuthHeaders(p.store.cookies(), origin, time.Now())
}
