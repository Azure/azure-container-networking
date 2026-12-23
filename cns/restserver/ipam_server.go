package restserver

import (
	stderrors "errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/labstack/echo/v4"
)

// IPAMUnixSocketPath is the path of the CNS IPAM Unix socket.
const IPAMUnixSocketPath = "/var/run/azure-cns/cns.sock"

const ipamReadHeaderTimeout = 5 * time.Second

type ipamSocket struct {
	path   string
	routes map[string]http.HandlerFunc
}

type ipamServer struct {
	server   *http.Server
	listener net.Listener
}

func (s *ipamSocket) start(errChan chan<- error) (*ipamServer, error) {
	listener, err := listenIPAMSocket(s.path)
	if err != nil {
		return nil, fmt.Errorf("starting CNS IPAM Unix listener: %w", err)
	}

	e := echo.New()
	for path, handler := range s.routes {
		registerRoute(e, path, handler)
	}
	mux := http.NewServeMux()
	mountRoutes(mux, e)
	server := e.Server
	server.Handler = mux
	server.ReadHeaderTimeout = ipamReadHeaderTimeout
	ipam := &ipamServer{server: server, listener: listener}

	go func() {
		if err := server.Serve(listener); err != nil && !stderrors.Is(err, http.ErrServerClosed) && !stderrors.Is(err, net.ErrClosed) {
			errChan <- fmt.Errorf("serving CNS IPAM Unix socket: %w", err)
		}
	}()

	return ipam, nil
}

func (s *ipamServer) stop() {
	_ = s.server.Close()
	// Close the listener directly because server.Close does not close it if Serve has not started yet.
	_ = s.listener.Close()
}
