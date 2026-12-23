package restserver

import (
	"crypto/tls"
	stderrors "errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/ipamtls"
)

// IPAMUnixSocketPath is the path of the CNS IPAM Unix socket.
const IPAMUnixSocketPath = "/var/run/azure-cns/cns.sock"

const ipamReadHeaderTimeout = 5 * time.Second

type ipamServer struct {
	server   *http.Server
	listener net.Listener
}

// IPAMSocketPath selects the same endpoint for the listener, CNI and delete watcher.
func IPAMSocketPath(enabled bool, config *tls.Config) string {
	if !enabled {
		return ""
	}
	if config != nil {
		return ipamtls.SocketPath
	}
	return IPAMUnixSocketPath
}

func startIPAMServer(socketPath string, config *tls.Config, service *HTTPRestService, errChan chan<- error) (*ipamServer, error) {
	listener, err := listenIPAMSocket(socketPath)
	if err != nil {
		return nil, fmt.Errorf("starting CNS IPAM Unix listener: %w", err)
	}
	if config != nil {
		listener = tls.NewListener(listener, config)
	}

	mux := http.NewServeMux()
	mux.HandleFunc(cns.RequestIPConfig, NewIPAMHandler(service.RequestIPConfigHandler, "unix"))
	mux.HandleFunc(cns.RequestIPConfigs, NewIPAMHandler(service.RequestIPConfigsHandler, "unix"))
	mux.HandleFunc(cns.ReleaseIPConfig, NewIPAMHandler(service.ReleaseIPConfigHandler, "unix"))
	mux.HandleFunc(cns.ReleaseIPConfigs, NewIPAMHandler(service.ReleaseIPConfigsHandler, "unix"))
	server := &http.Server{Handler: mux, ReadHeaderTimeout: ipamReadHeaderTimeout}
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
