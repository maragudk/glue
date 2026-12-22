package http

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/alexedwards/scs/v2"
	"github.com/go-chi/chi/v5"
	"golang.org/x/sync/errgroup"

	"maragu.dev/httph"

	"maragu.dev/glue/html"
)

type Server struct {
	baseURL            string
	csp                func(opts *httph.ContentSecurityPolicyOptions)
	htmlPage           html.PageFunc
	httpLogoutInjector func(*Router)
	httpRouterInjector func(*Router)
	log                *slog.Logger
	permissionsGetter  permissionsGetter
	r                  *Router
	server             *http.Server
	userActiveChecker  userActiveChecker
}

type NewServerOptions struct {
	Address  string
	BaseURL  string
	CSP      func(opts *httph.ContentSecurityPolicyOptions)
	HTMLPage html.PageFunc

	// HTTPLogoutInjector replaces the built-in logout route. If nil, the server registers [Logout].
	//
	// It is called when [Server.Start] sets up the routes, just before HTTPRouterInjector. The [Router] it
	// gets is a group inside the one for HTML routes, so handlers registered on it run with the session
	// loaded and, if a user is signed in, with the user ID in the context, as well as the permissions if
	// PermissionsGetter is set. Middleware added to the group applies to its own routes only.
	//
	// The server registers no logout route of its own when this is set, so if the function doesn't register
	// one, usually POST /logout, there is none. The replacement handler is responsible for destroying the
	// session of a signed-in user, with [Router.SM], and for redirecting afterwards, including any support
	// for the redirect query parameter that [Logout] has. Requests without a signed-in user reach the
	// handler too, and [GetUserIDFromContext] returns nil for those.
	HTTPLogoutInjector func(*Router)

	HTTPRouterInjector func(*Router)
	Log                *slog.Logger
	PermissionsGetter  permissionsGetter
	SecureCookie       bool
	SessionStore       scs.Store
	UserActiveChecker  userActiveChecker
	WriteTimeout       time.Duration
}

func NewServer(opts NewServerOptions) *Server {
	if opts.Log == nil {
		opts.Log = slog.New(slog.DiscardHandler)
	}

	if opts.Address == "" {
		opts.Address = ":8080"
	}

	if opts.WriteTimeout == 0 {
		opts.WriteTimeout = 10 * time.Second
	}

	sm := scs.New()
	if opts.SessionStore != nil {
		sm.Store = opts.SessionStore
	}
	sm.Lifetime = 365 * 24 * time.Hour
	sm.Cookie.Name = fmt.Sprintf("session_%x", sha256.Sum256([]byte(opts.BaseURL)))
	sm.Cookie.Secure = opts.SecureCookie

	mux := &TracingMux{mux: chi.NewRouter()}

	return &Server{
		baseURL:            opts.BaseURL,
		csp:                opts.CSP,
		htmlPage:           opts.HTMLPage,
		httpLogoutInjector: opts.HTTPLogoutInjector,
		httpRouterInjector: opts.HTTPRouterInjector,
		log:                opts.Log,
		permissionsGetter:  opts.PermissionsGetter,
		r:                  &Router{Mux: mux, SM: sm},
		server: &http.Server{
			Addr:         opts.Address,
			ErrorLog:     slog.NewLogLogger(opts.Log.Handler(), slog.LevelError),
			Handler:      mux,
			IdleTimeout:  time.Minute,
			ReadTimeout:  10 * time.Second,
			WriteTimeout: opts.WriteTimeout,
		},
		userActiveChecker: opts.UserActiveChecker,
	}
}

// Start the server by setting up routes and listening on the supplied address.
func (s *Server) Start(ctx context.Context) error {
	s.log.InfoContext(ctx, "Starting server", "address", s.baseURL, "idleTimeout", s.server.IdleTimeout, "readTimeout", s.server.ReadTimeout, "writeTimeout", s.server.WriteTimeout)

	s.setupRoutes()

	eg, ctx := errgroup.WithContext(ctx)

	eg.Go(func() error {
		if err := s.server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	})

	eg.Go(func() error {
		<-ctx.Done()
		return s.stop(ctx)
	})

	return eg.Wait()
}

// stop the Server gracefully, waiting for existing HTTP connections to finish.
func (s *Server) stop(ctx context.Context) error {
	s.log.InfoContext(ctx, "Stopping server")

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()

	if err := s.server.Shutdown(ctx); err != nil {
		return err
	}

	s.log.InfoContext(ctx, "Stopped server")

	return nil
}
