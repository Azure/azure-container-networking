package restserver

import (
	"errors"
	"net/http"
	"strings"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/labstack/echo/v4"
)

func (s *HTTPRestService) registerRemoteRoutes(direct bool) {
	e := echo.New()
	for _, prefix := range []string{"", cns.V2Prefix} {
		handle := func(path string, h http.HandlerFunc) {
			registerRoute(e, prefix+path, h)
		}
		handle(cns.SetEnvironmentPath, s.setEnvironment)
		handle(cns.CreateNetworkPath, s.createNetwork)
		handle(cns.DeleteNetworkPath, s.deleteNetwork)
		handle(cns.GetHostLocalIPPath, s.getHostLocalIP)
		handle(cns.CreateOrUpdateNetworkContainer, s.createOrUpdateNetworkContainer)
		handle(cns.DeleteNetworkContainer, s.deleteNetworkContainer)
		handle(cns.GetInterfaceForContainer, s.getInterfaceForContainer)
		handle(cns.SetOrchestratorType, s.setOrchestratorType)
		handle(cns.GetNetworkContainerByOrchestratorContext, s.GetNetworkContainerByOrchestratorContext)
		handle(cns.GetAllNetworkContainers, s.GetAllNetworkContainers)
		handle(cns.AttachContainerToNetwork, s.attachNetworkContainerToNetwork)
		handle(cns.DetachContainerFromNetwork, s.detachNetworkContainerFromNetwork)
		handle(cns.CreateHnsNetworkPath, s.createHnsNetwork)
		handle(cns.DeleteHnsNetworkPath, s.deleteHnsNetwork)
		handle(cns.NumberOfCPUCoresPath, s.getNumberOfCPUCores)
		handle(cns.CreateHostNCApipaEndpointPath, s.CreateHostNCApipaEndpoint)
		handle(cns.DeleteHostNCApipaEndpointPath, s.DeleteHostNCApipaEndpoint)
		handle(cns.NmAgentSupportedApisPath, s.nmAgentSupportedApisHandler)
		handle(cns.GetHomeAz, s.getHomeAz)
		handle(cns.EndpointPath+"*", s.EndpointHandlerAPI)
		if direct {
			handle(cns.GetRNCSupport, s.getRNCSupport)
			handle(cns.GetVMUniqueID, s.getVMUniqueID)
			handle(cns.GetNCList, s.nmAgentNCListHandler)
		}
	}

	registerRoute(e, cns.PublishNetworkContainer, s.publishNetworkContainer)
	registerRoute(e, cns.UnpublishNetworkContainer, s.unpublishNetworkContainer)
	registerRoute(e, cns.PathDebugIPAddresses, s.HandleDebugIPAddresses)
	registerRoute(e, cns.PathDebugPodContext, s.HandleDebugPodContext)
	registerRoute(e, cns.PathDebugRestData, s.HandleDebugRestData)
	registerRoute(e, cns.NetworkContainersURLPath, s.getOrRefreshNetworkContainers)
	registerRoute(e, cns.GetNICResources, s.getNICResources)
	registerRoute(e, cns.RequestClaimResourceInfo, s.requestClaimResourceInfo)
	for path, handler := range s.ipamRoutes.tcp {
		registerRoute(e, path, handler)
	}

	// TLS can already receive requests. Finish registration before publishing Echo.
	mountRoutes(s.Listener.GetMux(), e, cns.EndpointPath, cns.V2Prefix+cns.EndpointPath)
}

type ipamRoutes struct {
	tcp  map[string]http.HandlerFunc
	unix *ipamSocket
}

func (s *HTTPRestService) ipamHandlers(transport string) map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		cns.RequestIPConfig:  NewIPAMHandler(s.RequestIPConfigHandler, transport),
		cns.RequestIPConfigs: NewIPAMHandler(s.RequestIPConfigsHandler, transport),
		cns.ReleaseIPConfig:  NewIPAMHandler(s.ReleaseIPConfigHandler, transport),
		cns.ReleaseIPConfigs: NewIPAMHandler(s.ReleaseIPConfigsHandler, transport),
	}
}

// RegisterLocalIPAMRoutes preserves the local server's POST-only API.
func (s *HTTPRestService) RegisterLocalIPAMRoutes(e *echo.Echo) {
	for path, handler := range s.ipamRoutes.tcp {
		e.POST(path, echo.WrapHandler(handler))
	}
}

func registerRoute(e *echo.Echo, path string, handler http.HandlerFunc) {
	// CNS handlers decide which methods to accept. Echo.Any covers only known methods.
	h := echo.WrapHandler(handler)
	e.Any(path, h)
	e.RouteNotFound(path, h)
}

func mountRoutes(mux *http.ServeMux, e *echo.Echo, subtrees ...string) {
	e.HTTPErrorHandler = func(err error, c echo.Context) {
		if errors.Is(err, echo.ErrNotFound) {
			http.NotFound(c.Response(), c.Request())
			return
		}
		e.DefaultHTTPErrorHandler(err, c)
	}

	// Keep Go's path cleanup and trailing slash redirects. Echo uses RawPath,
	// but Go decodes each segment without treating an escaped slash as a separator.
	serve := func(w http.ResponseWriter, r *http.Request) {
		if raw := r.URL.RawPath; raw != "" {
			if r.Pattern == "/" && strings.Count(raw, "/") != strings.Count(r.URL.Path, "/") {
				http.NotFound(w, r)
				return
			}
			r = r.Clone(r.Context())
			r.URL.RawPath = ""
		}
		e.ServeHTTP(w, r)
	}
	for _, prefix := range subtrees {
		mux.HandleFunc(prefix, serve)
	}
	mux.HandleFunc("/", serve)
}
