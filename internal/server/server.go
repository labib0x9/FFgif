package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/labib0x9/ffgif/internal/httpx"
	"github.com/labib0x9/ffgif/internal/static"

	"github.com/labib0x9/ffgif/internal/share"

	"github.com/labib0x9/ffgif/internal/media"

	"github.com/labib0x9/ffgif/internal/account"

	"github.com/labib0x9/ffgif/internal/friend"

	"github.com/labib0x9/ffgif/config"
	"github.com/labib0x9/ffgif/internal/port/cache"
)

type Server struct {
	server        *http.Server
	AuthHandler   *account.AuthHandler
	MediaHandler  *media.Handler
	ShareHandler  *share.Handler
	FriendHandler *friend.Handler
	UserHandler   *account.UserHandler
	staticHandler *static.Handler
}

func NewServer(
	AuthHandler *account.AuthHandler,
	MediaHandler *media.Handler,
	ShareHandler *share.Handler,
	FriendHandler *friend.Handler,
	UserHandler *account.UserHandler,
	staticHandler *static.Handler,
) *Server {
	return &Server{
		AuthHandler:   AuthHandler,
		MediaHandler:  MediaHandler,
		ShareHandler:  ShareHandler,
		FriendHandler: FriendHandler,
		UserHandler:   UserHandler,
		staticHandler: staticHandler,
	}
}

// Handler builds the full middleware chain and routes.
func (s *Server) Handler(rate cache.RateLimiter, cnf *config.Config) http.Handler {
	rateLimiter := httpx.NewRateLimiter(rate, 20, 35).WithTrustProxy(cnf.TrustProxy)
	httpx.InitAllowedOrigins(cnf)

	manager := httpx.NewManager()
	manager.Use(
		httpx.RequestId,
		httpx.SecurityHeaders,
		httpx.Cors,
		httpx.Preflight,
		httpx.Logger,
		rateLimiter.Limit(),
		httpx.MaxBody(httpx.DefaultMaxBody),
	)

	mux := http.NewServeMux()
	s.AuthHandler.RegisterRoutes(mux, manager)
	s.MediaHandler.RegisterRoutes(mux, manager)
	s.ShareHandler.RegisterRoutes(mux, manager)
	s.FriendHandler.RegisterRoutes(mux, manager)
	s.UserHandler.RegisterRoutes(mux, manager)
	s.staticHandler.RegisterRoutes(mux, manager)

	return manager.WrapMux(mux)
}

// Start listens and serves until Shutdown. A failure to listen is returned
// at once, so the caller can exit instead of running without a server.
func (s *Server) Start(rate cache.RateLimiter, cnf *config.Config) error {
	s.server = &http.Server{
		Addr:              fmt.Sprintf("%s:%d", cnf.Addr, cnf.Port),
		Handler:           s.Handler(rate, cnf),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}

	ln, err := net.Listen("tcp", s.server.Addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", s.server.Addr, err)
	}
	slog.Info("http server listening", "addr", ln.Addr().String())

	if err := s.server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (s *Server) Shutdown(ctx context.Context) error {
	if s.server == nil {
		return nil
	}
	return s.server.Shutdown(ctx)
}
