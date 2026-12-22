package http

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	g "maragu.dev/gomponents"
	"maragu.dev/is"

	"maragu.dev/glue/html"
	"maragu.dev/glue/model"
)

func TestServer_SetupRoutes(t *testing.T) {
	t.Run("renders the not-found page for an authenticated user with their props", func(t *testing.T) {
		var props html.PageProps
		s := NewServer(NewServerOptions{
			BaseURL: "https://example.com",
			HTMLPage: func(p html.PageProps, children ...g.Node) g.Node {
				props = p
				return g.Group(children)
			},
			PermissionsGetter: &mockPermissionsGetter{permissions: []model.Permission{"read"}},
			UserActiveChecker: &mockUserActiveChecker{active: true},
		})
		s.setupRoutes()

		req := httptest.NewRequest(http.MethodGet, "/no-such-path", nil)
		req.AddCookie(&http.Cookie{Name: s.r.SM.Cookie.Name, Value: newSessionToken(t, s, "u_123")})

		rec := httptest.NewRecorder()
		s.r.Mux.ServeHTTP(rec, req)

		is.Equal(t, http.StatusNotFound, rec.Code)
		is.Equal(t, "Not found", props.Title)
		is.NotNil(t, props.UserID)
		is.Equal(t, model.UserID("u_123"), *props.UserID)
		is.EqualSlice(t, []model.Permission{"read"}, props.Permissions)
		is.True(t, strings.Contains(rec.Body.String(), "<h1>Not found</h1>"))
	})

	t.Run("still routes matched paths, since the not-found handler only handles the rest", func(t *testing.T) {
		s := NewServer(NewServerOptions{
			BaseURL:  "https://example.com",
			HTMLPage: func(p html.PageProps, children ...g.Node) g.Node { return g.Group(children) },
			HTTPRouterInjector: func(r *Router) {
				r.Get("/thing", func(props html.PageProps) (g.Node, error) {
					return g.Text("the thing"), nil
				})
			},
			UserActiveChecker: &mockUserActiveChecker{active: true},
		})
		s.setupRoutes()

		rec := httptest.NewRecorder()
		s.r.Mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/thing", nil))

		is.Equal(t, http.StatusOK, rec.Code)
		is.Equal(t, "the thing", rec.Body.String())
	})

	t.Run("renders the not-found page for an anonymous user without a user ID", func(t *testing.T) {
		var props html.PageProps
		s := NewServer(NewServerOptions{
			BaseURL: "https://example.com",
			HTMLPage: func(p html.PageProps, children ...g.Node) g.Node {
				props = p
				return g.Group(children)
			},
			UserActiveChecker: &mockUserActiveChecker{active: true},
		})
		s.setupRoutes()

		rec := httptest.NewRecorder()
		s.r.Mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/no-such-path", nil))

		is.Equal(t, http.StatusNotFound, rec.Code)
		is.Equal(t, "Not found", props.Title)
		is.Nil(t, props.UserID)
	})

	t.Run("logs out with the built-in handler when there is no logout injector", func(t *testing.T) {
		s := NewServer(NewServerOptions{
			BaseURL:           "https://example.com",
			HTMLPage:          func(p html.PageProps, children ...g.Node) g.Node { return g.Group(children) },
			UserActiveChecker: &mockUserActiveChecker{active: true},
		})
		s.setupRoutes()

		token := newSessionToken(t, s, "u_123")
		rec := postLogout(s, token)

		is.Equal(t, http.StatusFound, rec.Code)
		is.Equal(t, "/", rec.Header().Get("Location"))
		is.True(t, !sessionExists(t, s, token), "the session should be destroyed")
	})

	t.Run("logs out with the injected handler instead of the built-in one, behind the same middleware", func(t *testing.T) {
		var props html.PageProps
		s := NewServer(NewServerOptions{
			BaseURL:  "https://example.com",
			HTMLPage: func(p html.PageProps, children ...g.Node) g.Node { return g.Group(children) },
			HTTPLogoutInjector: func(r *Router) {
				r.Post("/logout", func(p html.PageProps) (g.Node, error) {
					props = p
					if err := r.SM.Destroy(p.Ctx); err != nil {
						return nil, err
					}
					http.Redirect(p.W, p.R, "/so-long-and-thanks-for-all-the-fish", http.StatusSeeOther)
					return nil, nil
				})
			},
			PermissionsGetter: &mockPermissionsGetter{permissions: []model.Permission{"read"}},
			UserActiveChecker: &mockUserActiveChecker{active: true},
		})
		s.setupRoutes()

		token := newSessionToken(t, s, "u_123")
		rec := postLogout(s, token)

		is.Equal(t, http.StatusSeeOther, rec.Code)
		is.Equal(t, "/so-long-and-thanks-for-all-the-fish", rec.Header().Get("Location"))
		is.True(t, !sessionExists(t, s, token), "the session should be destroyed")

		userID := GetUserIDFromContext(props.Ctx)
		is.NotNil(t, userID)
		is.Equal(t, model.UserID("u_123"), *userID)
		is.EqualSlice(t, []model.Permission{"read"}, GetPermissionsFromContext(props.Ctx))
	})

	t.Run("does not serve logout at all when the logout injector registers nothing", func(t *testing.T) {
		var called int
		s := NewServer(NewServerOptions{
			BaseURL:            "https://example.com",
			HTMLPage:           func(p html.PageProps, children ...g.Node) g.Node { return g.Group(children) },
			HTTPLogoutInjector: func(r *Router) { called++ },
			UserActiveChecker:  &mockUserActiveChecker{active: true},
		})
		s.setupRoutes()

		token := newSessionToken(t, s, "u_123")
		rec := postLogout(s, token)

		is.Equal(t, 1, called)
		is.Equal(t, http.StatusNotFound, rec.Code)
		is.True(t, sessionExists(t, s, token), "the session should be left alone")
	})

	t.Run("keeps middleware added in the logout injector away from other routes", func(t *testing.T) {
		s := NewServer(NewServerOptions{
			BaseURL:  "https://example.com",
			HTMLPage: func(p html.PageProps, children ...g.Node) g.Node { return g.Group(children) },
			HTTPLogoutInjector: func(r *Router) {
				r.Use(func(next http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						w.Header().Set("X-Logout", "bye")
						next.ServeHTTP(w, r)
					})
				})
				r.Post("/logout", func(props html.PageProps) (g.Node, error) {
					return g.Text("bye"), nil
				})
			},
			HTTPRouterInjector: func(r *Router) {
				r.Get("/thing", func(props html.PageProps) (g.Node, error) {
					return g.Text("the thing"), nil
				})
			},
			UserActiveChecker: &mockUserActiveChecker{active: true},
		})
		s.setupRoutes()

		rec := postLogout(s, newSessionToken(t, s, "u_123"))
		is.Equal(t, http.StatusOK, rec.Code)
		is.Equal(t, "bye", rec.Header().Get("X-Logout"))

		rec = httptest.NewRecorder()
		s.r.Mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/thing", nil))
		is.Equal(t, http.StatusOK, rec.Code)
		is.Equal(t, "", rec.Header().Get("X-Logout"))
	})
}

// postLogout to the server with the given session token as the session cookie, and return the recorded response.
func postLogout(s *Server, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/logout", nil)
	req.AddCookie(&http.Cookie{Name: s.r.SM.Cookie.Name, Value: token})

	rec := httptest.NewRecorder()
	s.r.Mux.ServeHTTP(rec, req)

	return rec
}

// sessionExists reports whether the server's session store still holds a signed-in session for the given token.
func sessionExists(t *testing.T, s *Server, token string) bool {
	t.Helper()

	ctx, err := s.r.SM.Load(t.Context(), token)
	is.NotError(t, err)

	return s.r.SM.Exists(ctx, SessionUserIDKey)
}

// newSessionToken commits a session holding the given user ID to the server's session store, and returns
// the token to send as the session cookie.
func newSessionToken(t *testing.T, s *Server, userID model.UserID) string {
	t.Helper()

	ctx, err := s.r.SM.Load(t.Context(), "")
	is.NotError(t, err)

	s.r.SM.Put(ctx, SessionUserIDKey, string(userID))

	token, _, err := s.r.SM.Commit(ctx)
	is.NotError(t, err)

	return token
}

type mockUserActiveChecker struct {
	active bool
}

func (m *mockUserActiveChecker) IsUserActive(ctx context.Context, id model.UserID) (bool, error) {
	return m.active, nil
}

type mockPermissionsGetter struct {
	permissions []model.Permission
}

func (m *mockPermissionsGetter) GetPermissions(ctx context.Context, id model.UserID) ([]model.Permission, error) {
	return m.permissions, nil
}
