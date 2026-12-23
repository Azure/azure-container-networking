// Copyright 2017 Microsoft. All rights reserved.
// MIT License

package restserver

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/common"
	"github.com/Azure/azure-container-networking/cns/configuration"
	"github.com/Azure/azure-container-networking/cns/fakes"
	"github.com/Azure/azure-container-networking/cns/logger"
	"github.com/Azure/azure-container-networking/cns/nodesubnet"
	"github.com/Azure/azure-container-networking/cns/types"
	acncommon "github.com/Azure/azure-container-networking/common"
	"github.com/Azure/azure-container-networking/nmagent"
	"github.com/Azure/azure-container-networking/processlock"
	"github.com/Azure/azure-container-networking/store"
	"github.com/pkg/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	cnsJsonFileName = "azure-cns.json"
)

type IPAddress struct {
	XMLName   xml.Name `xml:"IPAddress"`
	Address   string   `xml:"Address,attr"`
	IsPrimary bool     `xml:"IsPrimary,attr"`
}

type IPSubnet struct {
	XMLName   xml.Name `xml:"IPSubnet"`
	Prefix    string   `xml:"Prefix,attr"`
	IPAddress []IPAddress
}

type Interface struct {
	XMLName    xml.Name `xml:"Interface"`
	MacAddress string   `xml:"MacAddress,attr"`
	IsPrimary  bool     `xml:"IsPrimary,attr"`
	IPSubnet   []IPSubnet
}

type xmlDocument struct {
	XMLName   xml.Name `xml:"Interfaces"`
	Interface []Interface
}

var (
	service           cns.HTTPService
	svc               *HTTPRestService
	mux               *http.ServeMux
	hostQueryResponse = xmlDocument{
		XMLName: xml.Name{Local: "Interfaces"},
		Interface: []Interface{{
			XMLName:    xml.Name{Local: "Interface"},
			MacAddress: "*",
			IsPrimary:  true,
			IPSubnet: []IPSubnet{
				{
					XMLName: xml.Name{Local: "IPSubnet"},
					Prefix:  "10.0.0.0/16",
					IPAddress: []IPAddress{
						{
							XMLName:   xml.Name{Local: "IPAddress"},
							Address:   "10.0.0.4",
							IsPrimary: true,
						},
					},
				},
			},
		}},
	}

	nc1 = createOrUpdateNetworkContainerParams{
		ncID:         "f47ac10b-58cc-0372-8567-0e02b2c3d479",
		ncIP:         "11.0.0.5",
		ncType:       cns.AzureContainerInstance,
		ncVersion:    "0",
		podName:      "testpod",
		podNamespace: "testpodnamespace",
	}
	nc2 = createOrUpdateNetworkContainerParams{
		ncID:         "f47ac10b-58cc-0372-8567-0e02b2c3d478",
		ncIP:         "11.0.0.5",
		ncType:       cns.AzureContainerInstance,
		ncVersion:    "0",
		podName:      "testpod",
		podNamespace: "testpodnamespace",
	}
	ncParams         = []createOrUpdateNetworkContainerParams{nc1, nc2}
	errMismatchedNCs = errors.New("GetNetworkContainers failed because NCs not matched")

	nc3 = createOrUpdateNetworkContainerParams{
		ncID:         "f47ac10b-58cc-0372-8567-0e02b2c3d477",
		ncIP:         "10.0.0.5",
		ncType:       cns.AzureContainerInstance,
		ncVersion:    "0",
		podName:      "testpod",
		podNamespace: "testpodnamespace",
	}
	nc4 = createOrUpdateNetworkContainerParams{
		ncID:         "f47ac10b-58cc-0372-8567-0e02b2c3d476",
		ncIP:         "20.0.0.5",
		ncType:       cns.AzureContainerInstance,
		ncVersion:    "0",
		podName:      "testpod",
		podNamespace: "testpodnamespace",
	}
	ncDualNicParams = []createOrUpdateNetworkContainerParams{nc3, nc4}
)

const (
	nmagentEndpoint = "localhost:9000"
)

type createOrUpdateNetworkContainerParams struct {
	ncID         string
	ncIP         string
	ncType       string
	ncVersion    string
	vnetID       string
	podName      string
	podNamespace string
	ipv6Config   cns.IPConfiguration
}

func getInterfaceInfo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(acncommon.ContentType, "application/xml")
	output, _ := xml.Marshal(hostQueryResponse)
	w.Write(output)
}

func nmagentHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(acncommon.ContentType, acncommon.JsonContent)

	if strings.Contains(r.RequestURI, "nc-nma-success") {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"httpStatusCode":"200","networkContainerId":"nc-nma-success","version":"0"}`))
	}

	if strings.Contains(r.RequestURI, "nc-nma-fail-version-mismatch") {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"httpStatusCode":"200","networkContainerId":"nc-nma-fail-version-mismatch","version":"0"}`))
	}

	if strings.Contains(r.RequestURI, "nc-nma-fail-500") {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"httpStatusCode":"200","networkContainerId":"nc-nma-fail-500","version":"0"}`))
	}

	if strings.Contains(r.RequestURI, "nc-nma-fail-unavailable") {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"httpStatusCode":"401","networkContainerId":"nc-nma-fail-unavailable","version":"0"}`))
	}
}

// Wraps the test run with service setup and teardown.
func TestMain(m *testing.M) {
	var err error
	logger.InitLogger("testlogs", 0, 0, "./")

	// Create the service. If CRD channel mode is needed, then at the start of the test,
	// it can stop the service (service.Stop), invoke startService again with new ServiceConfig (with CRD mode)
	// perform the test and then restore the service again.
	if err = startService(common.ServiceConfig{ChannelMode: cns.Direct}, configuration.CNSConfig{}); err != nil {
		fmt.Printf("Failed to start CNS Service. Error: %v", err)
		os.Exit(1)
	}

	// Setup mock nmagent server
	u, err := url.Parse("tcp://" + nmagentEndpoint)
	if err != nil {
		fmt.Println(err.Error())
	}

	nmAgentServer, err := acncommon.NewListener(u)
	if err != nil {
		fmt.Println(err.Error())
	}

	nmAgentServer.AddHandler("/getInterface", getInterfaceInfo)
	nmAgentServer.AddHandler("/", nmagentHandler)

	err = nmAgentServer.Start(make(chan error, 1))
	if err != nil {
		fmt.Printf("Failed to start agent, err:%v.\n", err)
		return
	}

	// Run tests.
	exitCode := m.Run()

	// Cleanup.
	service.Stop()
	nmAgentServer.Stop()

	os.Exit(exitCode)
}

func TestSetEnvironment(t *testing.T) {
	fmt.Println("Test: SetEnvironment")

	var resp cns.Response
	w := setEnv(t)

	err := decodeResponse(w, &resp)
	if err != nil || resp.ReturnCode != 0 {
		t.Errorf("SetEnvironment failed with response %+v", resp)
	} else {
		fmt.Printf("SetEnvironment Responded with %+v\n", resp)
	}
}

func TestSetOrchestratorType(t *testing.T) {
	fmt.Println("Test: TestSetOrchestratorType")

	setEnv(t)

	err := setOrchestratorType(t, cns.Kubernetes)
	if err != nil {
		t.Errorf("setOrchestratorType failed Err:%+v", err)
		t.Fatal(err)
	}
}

func TestSetOrchestratorTypePartitionPersistence(t *testing.T) {
	const (
		nodeID         = "node1"
		otherNodeID    = "node2"
		firstPartition = "partition1"
		nextPartition  = "partition2"
	)

	for _, tt := range []struct {
		name         string
		orchestrator string
		nodeID       string
		partition    string
		wantCode     types.ResponseCode
	}{
		{"set", cns.ServiceFabric, nodeID, firstPartition, types.Success},
		{"replace", cns.ServiceFabric, nodeID, nextPartition, types.Success},
		{"clear", cns.ServiceFabric, nodeID, "", types.Success},
		{"unsupported orchestrator", "unsupported", nodeID, nextPartition, types.UnsupportedOrchestratorType},
		{"different node with NCs", cns.ServiceFabric, otherNodeID, nextPartition, types.InvalidRequest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			statePath := filepath.Join(t.TempDir(), cnsJsonFileName)
			mainStore, err := store.NewJsonFileStore(statePath, nil, nil)
			require.NoError(t, err)
			s := &HTTPRestService{
				Service: &cns.Service{Service: &common.Service{}},
				store:   mainStore,
				state: &httpRestServiceState{
					OrchestratorType: cns.ServiceFabric,
					NodeID:           nodeID,
					DncPartitionKey:  "partition0",
					ContainerStatus:  map[string]containerstatus{"nc123": {}},
				},
			}
			require.NoError(t, s.saveState())
			body, err := json.Marshal(cns.SetOrchestratorTypeRequest{ //nolint:musttag // modifying existing struct is beyond scope of this test
				OrchestratorType: tt.orchestrator,
				NodeID:           tt.nodeID,
				DncPartitionKey:  tt.partition,
			})
			require.NoError(t, err)
			request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, cns.SetOrchestratorType, bytes.NewReader(body))
			writer := httptest.NewRecorder()
			s.setOrchestratorType(writer, request)
			var response cns.Response
			require.NoError(t, json.Unmarshal(writer.Body.Bytes(), &response))
			require.Equal(t, tt.wantCode, response.ReturnCode)

			wantPartition := "partition0"
			if tt.wantCode == types.Success {
				wantPartition = tt.partition
			}
			assert.Equal(t, wantPartition, s.state.DncPartitionKey)
			contents, err := os.ReadFile(statePath)
			require.NoError(t, err)
			var persisted map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(contents, &persisted))
			var savedState map[string]interface{}
			require.NoError(t, json.Unmarshal(persisted[storeKey], &savedState))
			assert.Equal(t, wantPartition, savedState["DncPartitionKey"])

			reopened, err := store.NewJsonFileStore(statePath, nil, nil)
			require.NoError(t, err)
			restarted := &HTTPRestService{
				Service: &cns.Service{Service: &common.Service{}},
				store:   reopened,
				state:   &httpRestServiceState{},
			}
			require.NoError(t, restarted.restoreState())
			assert.Equal(t, wantPartition, restarted.state.DncPartitionKey)
			assert.Equal(t, cns.ServiceFabric, restarted.state.OrchestratorType)
			assert.Equal(t, nodeID, restarted.state.NodeID)
		})
	}
}

func FirstByte(b []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return b
}

func FirstRequest(req *http.Request, err error) *http.Request {
	if err != nil {
		panic(err)
	}
	return req
}

func TestSetOrchestratorType_NCsPresent(t *testing.T) {
	present := ncList("present")
	tests := []struct {
		name          string
		service       *HTTPRestService
		writer        *httptest.ResponseRecorder
		request       *http.Request
		response      cns.Response
		wanthttperror bool
	}{
		{
			name: "Node already set, and has NCs, so registration should fail",
			service: &HTTPRestService{
				state: &httpRestServiceState{
					NodeID: "node1",
					ContainerStatus: map[string]containerstatus{
						"nc1": {},
					},
					ContainerIDByOrchestratorContext: map[string]*ncList{
						"nc1": &present,
					},
				},
			},
			writer: httptest.NewRecorder(),
			request: FirstRequest(http.NewRequestWithContext(
				context.TODO(), http.MethodPost, cns.SetOrchestratorType, bytes.NewReader(
					FirstByte(json.Marshal( //nolint:errchkjson //inline map, only using returned bytes
						cns.SetOrchestratorTypeRequest{
							OrchestratorType: "Kubernetes",
							DncPartitionKey:  "partition1",
							NodeID:           "node2",
						}))))),
			response: cns.Response{
				ReturnCode: types.InvalidRequest,
				Message:    "Invalid request since this node has already been registered as node1",
			},
			wanthttperror: false,
		},
		{
			name: "Node already set, with no NCs, so registration should succeed",
			service: &HTTPRestService{
				state: &httpRestServiceState{
					NodeID: "node1",
				},
			},
			writer: httptest.NewRecorder(),
			request: FirstRequest(http.NewRequestWithContext(
				context.TODO(), http.MethodPost, cns.SetOrchestratorType, bytes.NewReader(
					FirstByte(json.Marshal( //nolint:errchkjson //inline map, only using returned bytes
						cns.SetOrchestratorTypeRequest{
							OrchestratorType: "Kubernetes",
							DncPartitionKey:  "partition1",
							NodeID:           "node2",
						}))))),
			response: cns.Response{
				ReturnCode: types.Success,
				Message:    "",
			},
			wanthttperror: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var resp cns.Response
			// Since this is global, we have to replace the state
			oldstate := svc.state
			svc.state = tt.service.state
			mux.ServeHTTP(tt.writer, tt.request)
			// Replace back old state
			svc.state = oldstate

			err := decodeResponse(tt.writer, &resp)
			if tt.wanthttperror {
				assert.NotNil(t, err)
			} else {
				assert.NoError(t, err)
			}
			assert.Equal(t, tt.response, resp)
		})
	}
}

func TestDeleteContainerIDByOrchestratorContext(t *testing.T) {
	fmt.Println("Test: TestDeleteContainerIDByOrchestratorContext")

	setEnv(t)
	err := setOrchestratorType(t, cns.Kubernetes)
	if err != nil {
		t.Fatalf("TestDeleteContainerIDByOrchestratorContext failed with error:%+v", err)
	}

	// create two network containers
	for i := 0; i < len(ncDualNicParams); i++ {
		err = createOrUpdateNetworkContainerWithParams(ncDualNicParams[i])
		if err != nil {
			t.Fatalf("createOrUpdateNetworkContainerWithParams failed with error:%+v", err)
		}
	}

	_, err = getAllNetworkContainers(t, ncDualNicParams)
	if err != nil {
		t.Fatalf("TestGetAllNetworkContainers failed with error:%+v", err)
	}

	svc = service.(*HTTPRestService)

	// get ncList based on orchestratorContext
	orchestratorContext := ncDualNicParams[0].podName + ncDualNicParams[0].podNamespace
	// i.e, ncs is {"testpodtestpodnamespace": "Swift_1abc,Swift_2abc"}
	ncs := svc.state.ContainerIDByOrchestratorContext[orchestratorContext]

	// delete "Swift_1abc" NC first:
	err = deleteNetworkContainerWithParams(ncDualNicParams[0])
	if err != nil {
		t.Fatalf("createOrUpdateNetworkContainerWithParams failed with error:%+v", err)
	}

	expectedNC := "Swift_" + ncDualNicParams[1].ncID
	if ncList(expectedNC) != *ncs {
		t.Fatalf("failed to delete first NCID %s", ncDualNicParams[0].ncID)
	}

	// delete second NC "Swift_2abc", the svc.state.ContainerIDByOrchestratorContext map should be empty
	err = deleteNetworkContainerWithParams(ncDualNicParams[1])
	if err != nil {
		t.Fatalf("createOrUpdateNetworkContainerWithParams failed with error:%+v", err)
	}

	if *ncs != "" || len(svc.state.ContainerIDByOrchestratorContext) != 0 {
		t.Fatal("failed to delete all NCs and ContainerIDByOrchestratorContext object")
	}
}

func TestDeleteNetworkContainers(t *testing.T) {
	fmt.Println("Test: TestDeleteNetworkContainers")

	setEnv(t)
	err := setOrchestratorType(t, cns.Kubernetes)
	if err != nil {
		t.Fatalf("TestDeleteNetworkContainer failed with error:%+v", err)
	}

	// create two network containers
	for i := 0; i < len(ncDualNicParams); i++ {
		err = createOrUpdateNetworkContainerWithParams(ncDualNicParams[i])
		if err != nil {
			t.Fatalf("createOrUpdateNetworkContainerWithParams failed with error:%+v", err)
		}
	}

	ncResponses, err := getAllNetworkContainers(t, ncDualNicParams)
	if err != nil {
		t.Fatalf("TestGetAllNetworkContainers failed with error:%+v", err)
	}

	if len(ncResponses.NetworkContainers) != 2 {
		t.Fatalf("TestGetAllNetworkContainers failed to create dual network containers")
	}

	// delete one NC(nc3, 10.0.0.5)
	err = deleteNetworkContainerWithParams(ncDualNicParams[0])
	if err != nil {
		t.Fatalf("createOrUpdateNetworkContainerWithParams failed with error:%+v", err)
	}

	// get second NC info and check if it's equal to "Swift" + NCID
	ncResponse, err := getNetworkContainerByContext(ncDualNicParams[1])
	if err != nil {
		t.Errorf("TestGetNetworkContainerByOrchestratorContext failed Err:%+v", err)
		t.Fatal(err)
	}

	if strings.TrimPrefix(ncResponse.NetworkContainerID, cns.SwiftPrefix) != nc4.ncID {
		t.Fatal("failed to check second nc")
	}

	// delete second one
	err = deleteNetworkContainerWithParams(ncDualNicParams[1])
	if err != nil {
		t.Fatalf("createOrUpdateNetworkContainerWithParams failed with error:%+v", err)
	}

	ncResponses, err = getAllNetworkContainers(t, ncDualNicParams)
	if len(ncResponses.NetworkContainers) != 0 && err != nil {
		t.Fatalf("failed to remove all network containers")
	}
}

func TestGetNetworkContainerByOrchestratorContext(t *testing.T) {
	// requires more than 30 seconds to run
	fmt.Println("Test: TestGetNetworkContainerByOrchestratorContext")

	setEnv(t)
	setOrchestratorType(t, cns.Kubernetes)

	params := createOrUpdateNetworkContainerParams{
		ncID:         "f47ac10b-58cc-0372-8567-0e02b2c3d471",
		ncIP:         "11.0.0.5",
		ncType:       cns.AzureContainerInstance,
		ncVersion:    "0",
		podName:      "testpod",
		podNamespace: "testpodnamespace",
	}

	err := createOrUpdateNetworkContainerWithParams(params)
	if err != nil {
		t.Errorf("createOrUpdateNetworkContainerWithParams failed Err:%+v", err)
		t.Fatal(err)
	}

	mnma := &fakes.NMAgentClientFake{
		GetNCVersionListF: func(_ context.Context) (nmagent.NCVersionList, error) {
			return nmagent.NCVersionList{
				Containers: []nmagent.NCVersion{
					{
						// Must set it as params.ncID without cns.SwiftPrefix to mock real nmagent nc format.
						NetworkContainerID: params.ncID,
						Version:            params.ncVersion,
					},
				},
			}, nil
		},
	}

	cleanup := setMockNMAgent(svc, mnma)
	defer cleanup()

	fmt.Println("Now calling getNetworkContainerByContext")
	resp, err := getNetworkContainerByContext(params)
	if err != nil {
		t.Errorf("TestGetNetworkContainerByOrchestratorContext failed Err:%+v", err)
		t.Fatal(err)
	}
	expectCNSSuccess(t, resp.Response)

	fmt.Println("Now calling DeleteNetworkContainer")

	err = deleteNetworkContainerWithParams(params)
	if err != nil {
		t.Errorf("Deleting interface failed Err:%+v", err)
		t.Fatal(err)
	}

	err = getNonExistNetworkContainerByContext(params)
	if err != nil {
		t.Errorf("TestGetNetworkContainerByOrchestratorContext failed Err:%+v", err)
		t.Fatal(err)
	}
}

func TestGetNumOfCPUCores(t *testing.T) {
	fmt.Println("Test: getNumberOfCPUCores")

	var (
		err error
		req *http.Request
	)

	req, err = http.NewRequest(http.MethodGet, cns.NumberOfCPUCoresPath, nil)
	if err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	var numOfCoresResponse cns.NumOfCPUCoresResponse

	err = decodeResponse(w, &numOfCoresResponse)
	if err != nil || numOfCoresResponse.Response.ReturnCode != 0 {
		t.Errorf("getNumberOfCPUCores failed with response %+v", numOfCoresResponse)
	} else {
		fmt.Printf("getNumberOfCPUCores Responded with %+v\n", numOfCoresResponse)
	}
}

func TestGetNetworkContainerVFPPendingRetry(t *testing.T) {
	setEnv(t)
	require.NoError(t, setOrchestratorType(t, cns.Kubernetes))

	mnma := &fakes.NMAgentClientFake{}
	cleanupNMA := setMockNMAgent(svc, mnma)
	defer cleanupNMA()
	wsproxy := fakes.WireserverProxyFake{}
	cleanupWSP := setWireserverProxy(svc, &wsproxy)
	defer cleanupWSP()
	defer svc.SetOption(acncommon.OptVFPPendingRetryTimeoutMs, 0)

	params := createOrUpdateNetworkContainerParams{
		ncID:         "f47ac10b-58cc-0372-8567-0e02b2c3d479",
		ncIP:         "11.0.0.5",
		ncType:       cns.AzureContainerInstance,
		ncVersion:    "0",
		vnetID:       "vnet-vfp-retry",
		podName:      "testpod",
		podNamespace: "testpodnamespace",
	}

	// Fake NMAgent driven by the test case fields below; calls counts every NC version list call.
	calls, ncListedAfter, errAt := 0, 0, 0
	var callDelay time.Duration
	mnma.GetNCVersionListF = func(_ context.Context) (nmagent.NCVersionList, error) {
		calls++
		time.Sleep(callDelay)
		if calls == errAt {
			return nmagent.NCVersionList{}, nmagent.Error{Code: http.StatusTooManyRequests, Source: "wireserver"}
		}
		if calls <= ncListedAfter {
			return nmagent.NCVersionList{}, nil
		}
		return nmagent.NCVersionList{Containers: []nmagent.NCVersion{{NetworkContainerID: params.ncID, Version: params.ncVersion}}}, nil
	}

	tests := []struct {
		name          string
		timeoutMs     int                // CNS VFPPendingRetryTimeoutMs; 0 = retry off (one NMAgent check), >0 = re-check every 500 ms until it elapses
		ncListedAfter int                // retry on which the NC first shows up in NMAgent's NC version list (0 = first check, 100 = never)
		errAt         int                // NC version list call that returns a wireserver 429 (1 = first check, 2 = first retry, 0 = none)
		callDelay     time.Duration      // delay on every NC version list call, to model a slow wireserver
		wantCode      types.ResponseCode // return code CNS gives CNI
		wantCalls     int                // total NC version list calls CNS made
		wantWait      time.Duration
	}{
		{
			name:          "retry off (timeout 0): fails fast with code 31",
			timeoutMs:     0,
			ncListedAfter: 1,
			wantCode:      types.NetworkContainerVfpProgramPending,
			wantCalls:     1,
		},
		{
			name:          "retry on (timeout 3000ms): succeeds once NMAgent lists the NC",
			timeoutMs:     3000,
			ncListedAfter: 2,
			wantCode:      types.Success,
			wantCalls:     3,
			wantWait:      time.Second,
		},
		{
			name:          "retry on (timeout 1200ms): gives up at the timeout with code 31",
			timeoutMs:     1200,
			ncListedAfter: 100,
			wantCode:      types.NetworkContainerVfpProgramPending,
			wantCalls:     3,
			wantWait:      1200 * time.Millisecond,
		},
		{
			name:          "retry on (timeout 3000ms): wireserver 429 on a retry stops it and keeps code 31",
			timeoutMs:     3000,
			ncListedAfter: 100,
			errAt:         2,
			wantCode:      types.NetworkContainerVfpProgramPending,
			wantCalls:     2,
			wantWait:      vfpPendingRetryInterval,
		},
		{
			name:          "retry on (timeout 3000ms): wireserver 429 on the first check fails open as before",
			timeoutMs:     3000,
			ncListedAfter: 100,
			errAt:         1,
			wantCode:      types.Success,
			wantCalls:     1,
		},
		{
			name:          "retry on (timeout 800ms): slow wireserver is bounded by a timeout that starts after the initial check",
			timeoutMs:     800,
			ncListedAfter: 100,
			callDelay:     time.Second,
			wantCode:      types.NetworkContainerVfpProgramPending,
			wantCalls:     2,
			wantWait:      2 * time.Second,
		},
		{
			name:      "retry on: ready on the first check returns immediately",
			timeoutMs: 3000,
			wantCode:  types.Success,
			wantCalls: 1,
		},
		{
			name:          "retry on: deadline before first retry makes no extra call",
			timeoutMs:     100,
			ncListedAfter: 100,
			wantCode:      types.NetworkContainerVfpProgramPending,
			wantCalls:     1,
			wantWait:      100 * time.Millisecond,
		},
		{
			name:          "retry on: configured budget is not capped by retry-go's default attempts",
			timeoutMs:     6200,
			ncListedAfter: 100,
			wantCode:      types.NetworkContainerVfpProgramPending,
			wantCalls:     13,
			wantWait:      6200 * time.Millisecond,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				require.NoError(t, createNC(params))
				defer func() { require.NoError(t, deleteNetworkContainerWithParams(params)) }()
				svc.SetOption(acncommon.OptVFPPendingRetryTimeoutMs, tt.timeoutMs)
				calls, ncListedAfter, errAt, callDelay = 0, tt.ncListedAfter, tt.errAt, tt.callDelay

				start := time.Now()
				resp, err := getNetworkContainerByContext(params)
				require.NoError(t, err)
				require.Equal(t, tt.wantCode, resp.Response.ReturnCode)
				require.Equal(t, tt.wantCalls, calls)
				require.Equal(t, tt.wantWait, time.Since(start))
			})
		})
	}
}

func TestGetNetworkContainerVersionStatus(t *testing.T) {
	setEnv(t)
	setOrchestratorType(t, cns.Kubernetes)

	mnma := &fakes.NMAgentClientFake{}
	cleanupNMA := setMockNMAgent(svc, mnma)
	defer cleanupNMA()

	wsproxy := fakes.WireserverProxyFake{}
	cleanupWSP := setWireserverProxy(svc, &wsproxy)
	defer cleanupWSP()

	params := createOrUpdateNetworkContainerParams{
		ncID:         "f47ac10b-58cc-0372-8567-0e02b2c3d475",
		ncIP:         "11.0.0.5",
		ncType:       cns.AzureContainerInstance,
		ncVersion:    "0",
		vnetID:       "vnet1",
		podName:      "testpod",
		podNamespace: "testpodnamespace",
	}

	err := createNC(params)
	if err != nil {
		t.Fatal("error creating NC: err:", err)
	}

	mnma.GetNCVersionListF = func(_ context.Context) (nmagent.NCVersionList, error) {
		return nmagent.NCVersionList{
			Containers: []nmagent.NCVersion{
				{
					// Must set it as params.ncID without cns.SwiftPrefix to mock real nmagent nc format.
					NetworkContainerID: params.ncID,
					Version:            params.ncVersion,
				},
			},
		}, nil
	}

	resp, err := getNetworkContainerByContext(params)
	if err != nil {
		t.Fatal("error getting NC: err:", err)
	}
	expectCNSSuccess(t, resp.Response)

	// Get NC goal state again to test the path where the NMA API doesn't need to be executed but
	// instead use the cached state ( in json ) of version status
	resp, err = getNetworkContainerByContext(params)
	if err != nil {
		t.Fatal("error getting NC with cached state: err:", err)
	}
	expectCNSSuccess(t, resp.Response)

	err = deleteNetworkContainerWithParams(params)
	if err != nil {
		t.Fatal("error deleting NC: err:", err)
	}

	// Testing the path where the NC version with CNS is higher than the one with NMAgent.
	// This indicates that the NMAgent is yet to program the NC version.
	params = createOrUpdateNetworkContainerParams{
		ncID:         "f47ac10b-58cc-0372-8567-0e02b2c3d474",
		ncIP:         "11.0.0.5",
		ncType:       cns.AzureContainerInstance,
		ncVersion:    "1",
		vnetID:       "vnet1",
		podName:      "testpod",
		podNamespace: "testpodnamespace",
	}

	mnma.GetNCVersionListF = func(_ context.Context) (nmagent.NCVersionList, error) {
		return nmagent.NCVersionList{
			Containers: []nmagent.NCVersion{
				{
					// Must set it as params.ncID without cns.SwiftPrefix to mock real nmagent nc format.
					NetworkContainerID: params.ncID,
					Version:            "0",
				},
			},
		}, nil
	}

	err = createNC(params)
	if err != nil {
		t.Fatal("error creating NC: err:", err)
	}

	resp, err = getNetworkContainerByContext(params)
	if err != nil {
		t.Fatal("error doing getNetworkContainerByContextExpectedError: err:", err)
	}
	expectCNSFailure(t, resp.Response)

	err = deleteNetworkContainerWithParams(params)
	if err != nil {
		t.Fatal("error deleting interface: err:", err)
	}

	// Testing the path where NMAgent response status code is not 200.
	params = createOrUpdateNetworkContainerParams{
		ncID:         "f47ac10b-58cc-0372-8567-0e02b2c3d473",
		ncIP:         "11.0.0.5",
		ncType:       cns.AzureContainerInstance,
		ncVersion:    "0",
		vnetID:       "vnet1",
		podName:      "testpod",
		podNamespace: "testpodnamespace",
	}

	mnma.GetNCVersionListF = func(_ context.Context) (nmagent.NCVersionList, error) {
		rsp := nmagent.NCVersionList{
			Containers: []nmagent.NCVersion{},
		}
		return rsp, errors.New("boom") //nolint:goerr113 // it's just a test
	}

	wsproxy.JoinNetworkFunc = func(_ context.Context, _ string, _ bool) (*http.Response, error) {
		return nil, errors.New("boom") //nolint:goerr113 // it's just a test
	}

	wsproxy.PublishNCFunc = func(_ context.Context, _ cns.NetworkContainerParameters, _ []byte) (*http.Response, error) {
		return nil, errors.New("boom") //nolint:goerr113 // it's just a test
	}

	err = createNC(params)
	if err == nil {
		t.Fatal("expected error creating NC but received none")
	}

	resp, err = getNetworkContainerByContext(params)
	if err != nil {
		t.Fatal("error getting network container: err:", err)
	}
	expectCNSSuccess(t, resp.Response)

	err = deleteNetworkContainerWithParams(params)
	if err != nil {
		t.Fatal("error deleting network container: err:", err)
	}

	// Testing the path where NMAgent response status code is 200 but embedded response is 401
	params = createOrUpdateNetworkContainerParams{
		ncID:         "f47ac10b-58cc-0372-8567-0e02b2c3d472",
		ncIP:         "11.0.0.5",
		ncType:       cns.AzureContainerInstance,
		ncVersion:    "0",
		vnetID:       "vnet1",
		podName:      "testpod",
		podNamespace: "testpodnamespace",
	}

	mnma.GetNCVersionListF = func(_ context.Context) (nmagent.NCVersionList, error) {
		rsp := nmagent.NCVersionList{
			Containers: []nmagent.NCVersion{},
		}
		return rsp, nil
	}

	wsproxy.JoinNetworkFunc = nil
	wsproxy.PublishNCFunc = nil

	err = createNC(params)
	if err != nil {
		t.Fatal("creating NC: err:", err)
	}

	resp, err = getNetworkContainerByContext(params)
	if err != nil {
		t.Fatal("error doing getting network container: err:", err)
	}
	expectCNSFailure(t, resp.Response)

	if err := deleteNetworkContainerWithParams(params); err != nil {
		t.Fatal("error deleting network container: err:", err)
	}
}

func createNC(params createOrUpdateNetworkContainerParams) error {
	if err := createOrUpdateNetworkContainerWithParams(params); err != nil {
		return fmt.Errorf("creating nc with params: %w", err)
	}

	createNetworkContainerURL := "http://" + nmagentEndpoint +
		"/machine/plugins/?comp=nmagent&type=NetworkManagement/interfaces/dummyIntf/networkContainers/dummyNCURL/authenticationToken/dummyT/api-version/1"

	err := publishNCViaCNS(params.vnetID, params.ncID, createNetworkContainerURL)
	if err != nil {
		return fmt.Errorf("publishing via CNS: %w", err)
	}
	return nil
}

func TestPublishNCViaCNS(t *testing.T) {
	fmt.Println("Test: publishNetworkContainer")

	wsproxy := fakes.WireserverProxyFake{}
	cleanup := setWireserverProxy(svc, &wsproxy)
	defer cleanup()

	createNetworkContainerURL := "http://" + nmagentEndpoint +
		"/machine/plugins/?comp=nmagent&type=NetworkManagement/interfaces/dummyIntf/networkContainers/dummyNCURL/authenticationToken/dummyT/api-version/1"
	err := publishNCViaCNS("vnet1", "ethWebApp", createNetworkContainerURL)
	if err != nil {
		t.Fatal(fmt.Errorf("publish container failed %w ", err))
	}

	createNetworkContainerURL = "http://" + nmagentEndpoint +
		"/machine/plugins/?comp=nmagent&type=NetworkManagement/interfaces/dummyIntf/networkContainers/dummyNCURL/authenticationTok/" +
		"8636c99d-7861-401f-b0d3-7e5b7dc8183c" +
		"/api-version/1"

	err = publishNCViaCNS("vnet1", "ethWebApp", createNetworkContainerURL)
	if err == nil {
		t.Fatal("Expected a bad request error due to create network url being incorrect")
	}

	createNetworkContainerURL = "http://" + nmagentEndpoint +
		"/machine/plugins/?comp=nmagent&NetworkManagement/interfaces/dummyIntf/networkContainers/dummyNCURL/authenticationToken/" +
		"8636c99d-7861-401f-b0d3-7e5b7dc8183c8636c99d-7861-401f-b0d3-7e5b7dc8183c" +
		"/api-version/1"

	err = publishNCViaCNS("vnet1", "ethWebApp", createNetworkContainerURL)
	if err == nil {
		t.Fatal("Expected a bad request error due to create network url having more characters than permitted in auth token")
	}
}

func TestPublishNC_NMAgentApplicationErrors(t *testing.T) {
	// wireserver may respond with a 200 OK header, but contain a non-200 httpStatusCode in the body,
	// corresponding to an application level error from nmagent. clients expect 200 success from cns
	// as well, and need to parse the embedded bytes for further handling.

	wireserverBody := `{"httpStatusCode":"401"}`

	wsproxy := fakes.WireserverProxyFake{
		PublishNCFunc: func(_ context.Context, _ cns.NetworkContainerParameters, _ []byte) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewBufferString(wireserverBody)),
			}, nil
		},
	}

	cleanup := setWireserverProxy(svc, &wsproxy)
	t.Cleanup(cleanup)

	joinNetworkURL := "http://" + nmagentEndpoint + "/dummyVnetURL"

	createNetworkContainerURL := "http://" + nmagentEndpoint +
		"/machine/plugins/?comp=nmagent&type=NetworkManagement/interfaces/dummyIntf/networkContainers/dummyNCURL/authenticationToken/dummyT/api-version/1"
	publishNCRequest := &cns.PublishNetworkContainerRequest{
		NetworkID:                         "foo",
		NetworkContainerID:                "bar",
		JoinNetworkURL:                    joinNetworkURL,
		CreateNetworkContainerURL:         createNetworkContainerURL,
		CreateNetworkContainerRequestBody: []byte("{\"version\":\"0\"}"),
	}

	var body bytes.Buffer
	err := json.NewEncoder(&body).Encode(publishNCRequest)
	if err != nil {
		t.Fatal("error encoding json: err:", err)
	}

	//nolint:noctx // also just a test
	req, err := http.NewRequest(http.MethodPost, cns.PublishNetworkContainer, &body)
	if err != nil {
		t.Fatal("error creating new HTTP request: err:", err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	expStatus := http.StatusOK
	gotStatus := w.Code
	if expStatus != gotStatus {
		t.Error("unexpected http status code: exp:", expStatus, "got:", gotStatus)
	}

	var resp cns.PublishNetworkContainerResponse
	//nolint:bodyclose // unnnecessary in a test
	err = json.NewDecoder(w.Result().Body).Decode(&resp)
	if err != nil {
		t.Fatal("unexpected error decoding JSON: err:", err)
	}

	expResponse := cns.PublishNetworkContainerResponse{
		Response:            cns.Response{ReturnCode: types.Success, Message: ""},
		PublishErrorStr:     "",
		PublishStatusCode:   http.StatusOK,
		PublishResponseBody: []byte(wireserverBody),
	}

	if expResponse.Response != resp.Response {
		t.Errorf("unexpected cns.Response: exp: %+v, got %+v", expResponse.Response, resp.Response)
	}

	if expResponse.PublishErrorStr != resp.PublishErrorStr {
		t.Errorf("unexpected PublishErrorStr: exp: %v, got %v", expResponse.PublishErrorStr, resp.PublishErrorStr)
	}

	if expResponse.PublishStatusCode != resp.PublishStatusCode {
		t.Errorf("unexpected PublishStatusCode: exp: %v, got %v", expResponse.PublishStatusCode, resp.PublishStatusCode)
	}

	if !bytes.Equal(expResponse.PublishResponseBody, resp.PublishResponseBody) {
		t.Errorf("unexpected PublishStatusCode: exp: %q, got %q", expResponse.PublishResponseBody, resp.PublishResponseBody)
	}
}

func TestPublishNCAllowsEmptyRequestBody(t *testing.T) {
	tests := []struct {
		name string
		body []byte
	}{
		{name: "nil body"},
		{name: "empty body", body: []byte{}},
		{name: "whitespace body", body: []byte(" \n\t")},
		{name: "empty object", body: []byte("{}")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var (
				joinUsedRNCPublisher bool
				publishedBody        []byte
			)

			wsproxy := fakes.WireserverProxyFake{
				JoinNetworkFunc: func(_ context.Context, _ string, useRNCPublisher bool) (*http.Response, error) {
					joinUsedRNCPublisher = useRNCPublisher
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
					}, nil
				},
				PublishNCFunc: func(_ context.Context, _ cns.NetworkContainerParameters, payload []byte) (*http.Response, error) {
					publishedBody = payload
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
					}, nil
				},
			}

			cleanup := setWireserverProxy(svc, &wsproxy)
			t.Cleanup(cleanup)

			joinNetworkURL := "http://" + nmagentEndpoint + "/dummyVnetURL"
			createNetworkContainerURL := "http://" + nmagentEndpoint +
				"/machine/plugins/?comp=nmagent&type=NetworkManagement/interfaces/dummyIntf/networkContainers/dummyNCURL/authenticationToken/dummyT/api-version/1"
			publishNCRequest := &cns.PublishNetworkContainerRequest{
				NetworkID:                         "foo",
				NetworkContainerID:                "bar",
				JoinNetworkURL:                    joinNetworkURL,
				CreateNetworkContainerURL:         createNetworkContainerURL,
				CreateNetworkContainerRequestBody: tt.body,
			}

			body := encodeRequestBody(t, publishNCRequest)

			//nolint:noctx // not needed in test
			req, err := http.NewRequest(http.MethodPost, cns.PublishNetworkContainer, &body)
			require.NoError(t, err)

			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)

			require.Equal(t, http.StatusOK, w.Code)

			var resp cns.PublishNetworkContainerResponse
			err = decodeResponse(w, &resp)
			require.NoError(t, err)
			require.Equal(t, types.Success, resp.Response.ReturnCode)
			require.False(t, joinUsedRNCPublisher)
			require.Equal(t, tt.body, publishedBody)
		})
	}
}

func TestPublishNCUsesOuterRNCPublisherFlag(t *testing.T) {
	const (
		networkID          = "vnet-publish-body-matrix"
		subnetName         = "subnet-publish-body-matrix"
		networkContainerID = "nc-publish-body-matrix"
	)

	tests := []struct {
		name                string
		body                []byte
		useRNCPublisher     bool
		wantHTTPStatus      int
		wantReturnCode      types.ResponseCode
		wantUseRNCPublisher bool
		wantJoinSubnetCalls int
		wantPublishCalls    int
	}{
		{
			name:                "empty object succeeds without rnc",
			body:                []byte(`{}`),
			wantHTTPStatus:      http.StatusOK,
			wantReturnCode:      types.Success,
			wantUseRNCPublisher: false,
			wantJoinSubnetCalls: 0,
			wantPublishCalls:    1,
		},
		{
			name:                "unknown fields succeed without rnc",
			body:                []byte(`{"someField":"someValue"}`),
			wantHTTPStatus:      http.StatusOK,
			wantReturnCode:      types.Success,
			wantUseRNCPublisher: false,
			wantJoinSubnetCalls: 0,
			wantPublishCalls:    1,
		},
		{
			name:                "invalid version type no longer blocks request",
			body:                []byte(`{"version":"bad"}`),
			wantHTTPStatus:      http.StatusOK,
			wantReturnCode:      types.Success,
			wantUseRNCPublisher: false,
			wantJoinSubnetCalls: 0,
			wantPublishCalls:    1,
		},
		{
			name:                "outer rnc flag triggers subnet join",
			body:                []byte(`{"version":"bad"}`),
			useRNCPublisher:     true,
			wantHTTPStatus:      http.StatusOK,
			wantReturnCode:      types.Success,
			wantUseRNCPublisher: true,
			wantJoinSubnetCalls: 1,
			wantPublishCalls:    1,
		},
		{
			name:                "invalid json body is forwarded unchanged",
			body:                []byte("invalid\n"),
			wantHTTPStatus:      http.StatusOK,
			wantReturnCode:      types.Success,
			wantUseRNCPublisher: false,
			wantJoinSubnetCalls: 0,
			wantPublishCalls:    1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var nmaSupportChecks int
			cleanupNMA := setMockNMAgent(svc, &fakes.NMAgentClientFake{
				SupportedAPIsF: func(_ context.Context) ([]string, error) {
					nmaSupportChecks++
					return nil, nil
				},
			})
			t.Cleanup(cleanupNMA)

			var (
				joinSubnetCalls int
				publishCalls    int
				capturedJoinRNC bool
				capturedBody    []byte
			)

			wsproxy := fakes.WireserverProxyFake{
				JoinNetworkFunc: func(_ context.Context, _ string, useRNCPublisher bool) (*http.Response, error) {
					capturedJoinRNC = useRNCPublisher
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
					}, nil
				},
				JoinSubnetFunc: func(_ context.Context, vnetID, gotSubnetName string, _ cns.NetworkContainerParameters) (*http.Response, error) {
					joinSubnetCalls++
					require.Equal(t, networkID, vnetID)
					require.Equal(t, subnetName, gotSubnetName)
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
					}, nil
				},
				PublishNCFunc: func(_ context.Context, _ cns.NetworkContainerParameters, payload []byte) (*http.Response, error) {
					publishCalls++
					capturedBody = payload
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
					}, nil
				},
			}

			cleanup := setWireserverProxy(svc, &wsproxy)
			t.Cleanup(cleanup)

			createNetworkContainerURL := "http://" + nmagentEndpoint +
				"/machine/plugins/?comp=nmagent&type=NetworkManagement/interfaces/dummyIntf/networkContainers/dummyNCURL/authenticationToken/dummyT/api-version/1"
			publishNCRequest := &cns.PublishNetworkContainerRequest{
				NetworkID:                         networkID,
				SubnetName:                        subnetName,
				UseRNCPublisher:                   tt.useRNCPublisher,
				NetworkContainerID:                networkContainerID,
				JoinNetworkURL:                    "http://" + nmagentEndpoint + "/dummyVnetURL",
				CreateNetworkContainerURL:         createNetworkContainerURL,
				CreateNetworkContainerRequestBody: tt.body,
			}

			body := encodeRequestBody(t, publishNCRequest)

			//nolint:noctx // not needed in test
			req, err := http.NewRequest(http.MethodPost, cns.PublishNetworkContainer, &body)
			require.NoError(t, err)

			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			require.Equal(t, tt.wantHTTPStatus, w.Code)

			if tt.wantHTTPStatus == http.StatusOK {
				var resp cns.PublishNetworkContainerResponse
				err = decodeResponse(w, &resp)
				require.NoError(t, err)
				require.Equal(t, tt.wantReturnCode, resp.Response.ReturnCode)
				require.Equal(t, tt.wantUseRNCPublisher, capturedJoinRNC)
			}

			require.Equal(t, tt.wantJoinSubnetCalls, joinSubnetCalls)
			require.Equal(t, tt.wantPublishCalls, publishCalls)
			require.Equal(t, tt.body, capturedBody)
			require.Zero(t, nmaSupportChecks)
		})
	}
}

func TestPublishNCWithRNCPublisherJoinsSubnetEveryTime(t *testing.T) {
	const (
		networkID          = "vnet-rnc-publish"
		subnetName         = "subnet-rnc-publish"
		networkContainerID = "nc-rnc-publish"
	)

	var (
		joinSubnetCalls int
		publishCalls    int
	)

	wsproxy := fakes.WireserverProxyFake{
		JoinNetworkFunc: func(_ context.Context, vnetID string, useRNCPublisher bool) (*http.Response, error) {
			require.Equal(t, networkID, vnetID)
			require.True(t, useRNCPublisher)
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
			}, nil
		},
		JoinSubnetFunc: func(_ context.Context, vnetID, gotSubnetName string, _ cns.NetworkContainerParameters) (*http.Response, error) {
			joinSubnetCalls++
			require.Equal(t, networkID, vnetID)
			require.Equal(t, subnetName, gotSubnetName)
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
			}, nil
		},
		PublishNCFunc: func(_ context.Context, _ cns.NetworkContainerParameters, _ []byte) (*http.Response, error) {
			publishCalls++
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
			}, nil
		},
	}

	cleanup := setWireserverProxy(svc, &wsproxy)
	t.Cleanup(cleanup)

	createNetworkContainerURL := "http://" + nmagentEndpoint +
		"/machine/plugins/?comp=nmagent&type=NetworkManagement/interfaces/dummyIntf/networkContainers/dummyNCURL/authenticationToken/dummyT/api-version/1"
	publishNCRequest := &cns.PublishNetworkContainerRequest{
		NetworkID:                         networkID,
		SubnetName:                        subnetName,
		UseRNCPublisher:                   true,
		NetworkContainerID:                networkContainerID,
		JoinNetworkURL:                    "http://" + nmagentEndpoint + "/dummyVnetURL",
		CreateNetworkContainerURL:         createNetworkContainerURL,
		CreateNetworkContainerRequestBody: []byte(`{}`),
	}

	for i := 0; i < 2; i++ {
		body := encodeRequestBody(t, publishNCRequest)

		//nolint:noctx // not needed in test
		req, err := http.NewRequest(http.MethodPost, cns.PublishNetworkContainer, &body)
		require.NoError(t, err)

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		var resp cns.PublishNetworkContainerResponse
		err = decodeResponse(w, &resp)
		require.NoError(t, err)
		require.Equal(t, types.Success, resp.Response.ReturnCode)
	}

	require.Equal(t, 2, joinSubnetCalls)
	require.Equal(t, 2, publishCalls)
}

func TestPublishNCWithRNCPublisherSubnetJoinFailure(t *testing.T) {
	const (
		networkID          = "vnet-rnc-subnet-failure"
		subnetName         = "subnet-rnc-subnet-failure"
		networkContainerID = "nc-rnc-subnet-failure"
	)

	var publishCalls int

	wsproxy := fakes.WireserverProxyFake{
		JoinSubnetFunc: func(context.Context, string, string, cns.NetworkContainerParameters) (*http.Response, error) {
			return nil, errors.New("subnet join failed")
		},
		PublishNCFunc: func(context.Context, cns.NetworkContainerParameters, []byte) (*http.Response, error) {
			publishCalls++
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
			}, nil
		},
	}

	cleanup := setWireserverProxy(svc, &wsproxy)
	t.Cleanup(cleanup)

	createNetworkContainerURL := "http://" + nmagentEndpoint +
		"/machine/plugins/?comp=nmagent&type=NetworkManagement/interfaces/dummyIntf/networkContainers/dummyNCURL/authenticationToken/dummyT/api-version/1"
	publishNCRequest := &cns.PublishNetworkContainerRequest{
		NetworkID:                         networkID,
		SubnetName:                        subnetName,
		UseRNCPublisher:                   true,
		NetworkContainerID:                networkContainerID,
		JoinNetworkURL:                    "http://" + nmagentEndpoint + "/dummyVnetURL",
		CreateNetworkContainerURL:         createNetworkContainerURL,
		CreateNetworkContainerRequestBody: []byte(`{}`),
	}

	body := encodeRequestBody(t, publishNCRequest)

	//nolint:noctx // not needed in test
	req, err := http.NewRequest(http.MethodPost, cns.PublishNetworkContainer, &body)
	require.NoError(t, err)

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	var resp cns.PublishNetworkContainerResponse
	err = decodeResponse(w, &resp)
	require.NoError(t, err)
	require.Equal(t, types.SubnetJoinFailed, resp.Response.ReturnCode)
	require.Contains(t, resp.PublishErrorStr, "subnet join failed")
	require.Zero(t, publishCalls)
}

func TestPublishNCWithRNCPublisherSubnetJoinNon200(t *testing.T) {
	const (
		networkID          = "vnet-rnc-subnet-status-failure"
		subnetName         = "subnet-rnc-subnet-status-failure"
		networkContainerID = "nc-rnc-subnet-status-failure"
	)

	var publishCalls int
	const subnetJoinStatusCode = http.StatusInternalServerError
	subnetJoinBody := []byte(`{"httpStatusCode":"500"}`)

	wsproxy := fakes.WireserverProxyFake{
		JoinSubnetFunc: func(context.Context, string, string, cns.NetworkContainerParameters) (*http.Response, error) {
			return &http.Response{
				StatusCode: subnetJoinStatusCode,
				Body:       io.NopCloser(bytes.NewBuffer(subnetJoinBody)),
			}, nil
		},
		PublishNCFunc: func(context.Context, cns.NetworkContainerParameters, []byte) (*http.Response, error) {
			publishCalls++
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
			}, nil
		},
	}

	cleanup := setWireserverProxy(svc, &wsproxy)
	t.Cleanup(cleanup)

	createNetworkContainerURL := "http://" + nmagentEndpoint +
		"/machine/plugins/?comp=nmagent&type=NetworkManagement/interfaces/dummyIntf/networkContainers/dummyNCURL/authenticationToken/dummyT/api-version/1"
	publishNCRequest := &cns.PublishNetworkContainerRequest{
		NetworkID:                         networkID,
		SubnetName:                        subnetName,
		UseRNCPublisher:                   true,
		NetworkContainerID:                networkContainerID,
		JoinNetworkURL:                    "http://" + nmagentEndpoint + "/dummyVnetURL",
		CreateNetworkContainerURL:         createNetworkContainerURL,
		CreateNetworkContainerRequestBody: []byte(`{}`),
	}

	body := encodeRequestBody(t, publishNCRequest)

	//nolint:noctx // not needed in test
	req, err := http.NewRequest(http.MethodPost, cns.PublishNetworkContainer, &body)
	require.NoError(t, err)

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	var resp cns.PublishNetworkContainerResponse
	err = decodeResponse(w, &resp)
	require.NoError(t, err)
	require.Equal(t, types.SubnetJoinFailed, resp.Response.ReturnCode)
	require.Equal(t, subnetJoinStatusCode, resp.PublishStatusCode)
	require.Equal(t, subnetJoinBody, resp.PublishResponseBody)
	require.Zero(t, publishCalls)
}

func TestPublishNCWithRNCPublisherDisabledSkipsSubnetJoin(t *testing.T) {
	var (
		joinSubnetCalls int
		publishCalls    int
	)

	wsproxy := fakes.WireserverProxyFake{
		JoinSubnetFunc: func(context.Context, string, string, cns.NetworkContainerParameters) (*http.Response, error) {
			joinSubnetCalls++
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
			}, nil
		},
		PublishNCFunc: func(_ context.Context, _ cns.NetworkContainerParameters, _ []byte) (*http.Response, error) {
			publishCalls++
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
			}, nil
		},
	}

	cleanup := setWireserverProxy(svc, &wsproxy)
	t.Cleanup(cleanup)

	createNetworkContainerURL := "http://" + nmagentEndpoint +
		"/machine/plugins/?comp=nmagent&type=NetworkManagement/interfaces/dummyIntf/networkContainers/dummyNCURL/authenticationToken/dummyT/api-version/1"
	publishNCRequest := &cns.PublishNetworkContainerRequest{
		NetworkID:                         "vnet-rnc-disabled-publish",
		SubnetName:                        "subnet-rnc-disabled-publish",
		UseRNCPublisher:                   false,
		NetworkContainerID:                "nc-rnc-disabled-publish",
		JoinNetworkURL:                    "http://" + nmagentEndpoint + "/dummyVnetURL",
		CreateNetworkContainerURL:         createNetworkContainerURL,
		CreateNetworkContainerRequestBody: []byte(`{}`),
	}

	body := encodeRequestBody(t, publishNCRequest)
	//nolint:noctx // not needed in test
	req, err := http.NewRequest(http.MethodPost, cns.PublishNetworkContainer, &body)
	require.NoError(t, err)

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	var resp cns.PublishNetworkContainerResponse
	err = decodeResponse(w, &resp)
	require.NoError(t, err)
	require.Equal(t, types.Success, resp.Response.ReturnCode)
	require.Zero(t, joinSubnetCalls)
	require.Equal(t, 1, publishCalls)
}

func TestPublishNCWithRNCPublisherDoesNotProbeNMAgentSupport(t *testing.T) {
	tests := []struct {
		name          string
		supportedAPIs func(context.Context) ([]string, error)
	}{
		{
			name: "rnc api not advertised",
			supportedAPIs: func(context.Context) ([]string, error) {
				return []string{GetHomeAzAPIName}, nil
			},
		},
		{
			name: "supported apis query fails",
			supportedAPIs: func(context.Context) ([]string, error) {
				return nil, errors.New("nmagent unreachable")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cleanupNMA := setMockNMAgent(svc, &fakes.NMAgentClientFake{SupportedAPIsF: tt.supportedAPIs})
			t.Cleanup(cleanupNMA)

			var (
				joinSubnetCalls int
				publishCalls    int
			)

			wsproxy := fakes.WireserverProxyFake{
				JoinNetworkFunc: func(_ context.Context, _ string, useRNCPublisher bool) (*http.Response, error) {
					require.True(t, useRNCPublisher)
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
					}, nil
				},
				JoinSubnetFunc: func(context.Context, string, string, cns.NetworkContainerParameters) (*http.Response, error) {
					joinSubnetCalls++
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
					}, nil
				},
				PublishNCFunc: func(_ context.Context, _ cns.NetworkContainerParameters, _ []byte) (*http.Response, error) {
					publishCalls++
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
					}, nil
				},
			}

			cleanup := setWireserverProxy(svc, &wsproxy)
			t.Cleanup(cleanup)

			createNetworkContainerURL := "http://" + nmagentEndpoint +
				"/machine/plugins/?comp=nmagent&type=NetworkManagement/interfaces/dummyIntf/networkContainers/dummyNCURL/authenticationToken/dummyT/api-version/1"
			publishNCRequest := &cns.PublishNetworkContainerRequest{
				NetworkID:                         "vnet-rnc-unsupported-publish",
				SubnetName:                        "subnet-rnc-unsupported-publish",
				UseRNCPublisher:                   true,
				NetworkContainerID:                "nc-rnc-unsupported-publish",
				JoinNetworkURL:                    "http://" + nmagentEndpoint + "/dummyVnetURL",
				CreateNetworkContainerURL:         createNetworkContainerURL,
				CreateNetworkContainerRequestBody: []byte(`{}`),
			}

			body := encodeRequestBody(t, publishNCRequest)
			//nolint:noctx // not needed in test
			req, err := http.NewRequest(http.MethodPost, cns.PublishNetworkContainer, &body)
			require.NoError(t, err)

			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)

			var resp cns.PublishNetworkContainerResponse
			err = decodeResponse(w, &resp)
			require.NoError(t, err)
			require.Equal(t, types.Success, resp.Response.ReturnCode)
			require.Equal(t, 1, joinSubnetCalls)
			require.Equal(t, 1, publishCalls)
		})
	}
}

func TestPublishNCWithRNCPublisherEmptySubnetNameRejected(t *testing.T) {
	var (
		joinSubnetCalls int
		publishCalls    int
	)

	wsproxy := fakes.WireserverProxyFake{
		JoinSubnetFunc: func(context.Context, string, string, cns.NetworkContainerParameters) (*http.Response, error) {
			joinSubnetCalls++
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
			}, nil
		},
		PublishNCFunc: func(context.Context, cns.NetworkContainerParameters, []byte) (*http.Response, error) {
			publishCalls++
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
			}, nil
		},
	}

	cleanup := setWireserverProxy(svc, &wsproxy)
	t.Cleanup(cleanup)

	createNetworkContainerURL := "http://" + nmagentEndpoint +
		"/machine/plugins/?comp=nmagent&type=NetworkManagement/interfaces/dummyIntf/networkContainers/dummyNCURL/authenticationToken/dummyT/api-version/1"
	publishNCRequest := &cns.PublishNetworkContainerRequest{
		NetworkID:                         "vnet-rnc-empty-subnet-publish",
		SubnetName:                        "",
		UseRNCPublisher:                   true,
		NetworkContainerID:                "nc-rnc-empty-subnet-publish",
		JoinNetworkURL:                    "http://" + nmagentEndpoint + "/dummyVnetURL",
		CreateNetworkContainerURL:         createNetworkContainerURL,
		CreateNetworkContainerRequestBody: []byte(`{}`),
	}

	body := encodeRequestBody(t, publishNCRequest)
	//nolint:noctx // not needed in test
	req, err := http.NewRequest(http.MethodPost, cns.PublishNetworkContainer, &body)
	require.NoError(t, err)

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Zero(t, joinSubnetCalls)
	require.Zero(t, publishCalls)
}

func publishNCViaCNS(
	networkID,
	networkContainerID,
	createNetworkContainerURL string,
) error {
	var (
		body bytes.Buffer
		resp cns.PublishNetworkContainerResponse
	)

	joinNetworkURL := "http://" + nmagentEndpoint + "/dummyVnetURL"

	publishNCRequest := &cns.PublishNetworkContainerRequest{
		NetworkID:                         networkID,
		NetworkContainerID:                networkContainerID,
		JoinNetworkURL:                    joinNetworkURL,
		CreateNetworkContainerURL:         createNetworkContainerURL,
		CreateNetworkContainerRequestBody: []byte("{\"version\":\"0\"}"),
	}

	json.NewEncoder(&body).Encode(publishNCRequest)
	req, err := http.NewRequest(http.MethodPost, cns.PublishNetworkContainer, &body)
	if err != nil {
		return fmt.Errorf("Failed to create publish request %w", err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	err = decodeResponse(w, &resp)
	if err != nil || resp.Response.ReturnCode != 0 {
		return fmt.Errorf("decoding response: %w", err)
	}

	expStatus := http.StatusOK
	gotStatus := resp.PublishStatusCode
	if gotStatus != expStatus {
		// nolint:goerr113 // this is okay in a test:
		return fmt.Errorf("unsuccessful request. exp: %d, got: %d", expStatus, gotStatus)
	}

	// ensure that there is an NMA body for legacy purposes
	nmaResp := make(map[string]any)
	err = json.Unmarshal(resp.PublishResponseBody, &nmaResp)
	if err != nil {
		return fmt.Errorf("decoding response body from nmagent: %w", err)
	}

	if statusStr, ok := nmaResp["httpStatusCode"]; ok {
		bodyStatus, err := strconv.Atoi(statusStr.(string))
		if err != nil {
			return fmt.Errorf("parsing http status string from nmagent: %w", err)
		}

		if bodyStatus != expStatus {
			// nolint:goerr113 // this is okay in a test:
			return fmt.Errorf("unexpected status in body. exp: %d, got %d", expStatus, bodyStatus)
		}
	}

	fmt.Printf("PublishNetworkContainer succeded with response %+v, raw:%+v\n", resp, w.Body)
	return nil
}

func TestUnpublishNCViaCNS(t *testing.T) {
	wsProxy := fakes.WireserverProxyFake{}
	cleanup := setWireserverProxy(svc, &wsProxy)
	defer cleanup()

	// create a network container as the subject of this test.
	createNetworkContainerURL := "http://" + nmagentEndpoint +
		"/machine/plugins/?comp=nmagent&type=NetworkManagement/interfaces/dummyIntf/networkContainers/dummyNCURL/authenticationToken/dummyT/api-version/1"
	err := publishNCViaCNS("vnet1", "ethWebApp", createNetworkContainerURL)
	if err != nil {
		t.Fatal(fmt.Errorf("publish container failed %w ", err))
	}

	// prior to the actual deletion, attempt to delete using an invalid URL (by
	// omitting a letter from "authenticationToken"). This should fail:
	deleteNetworkContainerURL := "http://" + nmagentEndpoint +
		"/machine/plugins/?comp=nmagent&type=NetworkManagement/interfaces/dummyIntf/networkContainers/dummyNCURL/authenticationToke/" +
		"8636c99d-7861-401f-b0d3-7e5b7dc8183c" +
		"/api-version/1/method/DELETE"
	err = unpublishNCViaCNS("vnet1", "ethWebApp", deleteNetworkContainerURL, []byte(`""`+"\n"))
	if err == nil {
		t.Fatal("Expected a bad request error due to delete network url being incorrect")
	}

	// also ensure that deleting a network container with an invalid
	// authentication token (one that is too long) also fails:
	deleteNetworkContainerURL = "http://" + nmagentEndpoint +
		"/machine/plugins/?comp=nmagent&NetworkManagement/interfaces/dummyIntf/networkContainers/dummyNCURL/authenticationToken/" +
		"8636c99d-7861-401f-b0d3-7e5b7dc8183c8636c99d-7861-401f-b0d3-7e5b7dc8183c" +
		"/api-version/1/method/DELETE"
	err = unpublishNCViaCNS("vnet1", "ethWebApp", deleteNetworkContainerURL, []byte(`""`+"\n"))
	if err == nil {
		t.Fatal("Expected a bad request error due to create network url having more characters than permitted in auth token")
	}

	// now actually perform the deletion:
	deleteNetworkContainerURL = "http://" + nmagentEndpoint +
		"/machine/plugins/?comp=nmagent&type=NetworkManagement/interfaces/dummyIntf/networkContainers/dummyNCURL/authenticationToken/dummyT/api-version/1/method/DELETE"
	err = unpublishNCViaCNS("vnet1", "ethWebApp", deleteNetworkContainerURL, []byte(`""`+"\n"))
	if err != nil {
		t.Fatal(err)
	}
}

func TestUnpublishViaCNSRequestBody(t *testing.T) {
	createNetworkContainerURL := "http://" + nmagentEndpoint +
		"/machine/plugins/?comp=nmagent&type=NetworkManagement/interfaces/dummyIntf/networkContainers/dummyNCURL/authenticationToken/dummyT/api-version/1"
	deleteNetworkContainerURL := "http://" + nmagentEndpoint +
		"/machine/plugins/?comp=nmagent&type=NetworkManagement/interfaces/dummyIntf/networkContainers/dummyNCURL/authenticationToken/dummyT/api-version/1/method/DELETE"
	vnet := "vnet1"
	wsProxy := fakes.WireserverProxyFake{}
	cleanup := setWireserverProxy(svc, &wsProxy)
	defer cleanup()

	tests := []struct {
		name         string
		ncID         string
		body         []byte
		requireError bool
	}{
		{
			name:         "Delete NC with invalid body",
			ncID:         "ncID1",
			body:         []byte(`invalid` + "\n"),
			requireError: true,
		},
		{
			name:         "Delete NC with valid non-AZR body",
			ncID:         "ncID2",
			body:         []byte(`""` + "\n"),
			requireError: false,
		},
		{
			name:         "Delete NC with valid AZR body",
			ncID:         "ncID3",
			body:         []byte(`{"azID":1,"azrEnabled":true}`),
			requireError: false,
		},
		{
			name:         "Delete NC with invalid AZR azID type",
			ncID:         "ncID4",
			body:         []byte(`{"azID":"bad","azrEnabled":true}`),
			requireError: true,
		},
		{
			name:         "Delete NC with empty object body",
			ncID:         "ncID5",
			body:         []byte(`{}`),
			requireError: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errPublish := publishNCViaCNS(vnet, tt.ncID, createNetworkContainerURL)
			require.NoError(t, errPublish)
			errUnpublish := unpublishNCViaCNS(vnet, tt.ncID, deleteNetworkContainerURL, tt.body)
			if tt.requireError {
				require.Error(t, errUnpublish)
				require.Contains(t, errUnpublish.Error(), "error decoding json")
			} else {
				require.NoError(t, errUnpublish)
			}
		})
	}
}

func TestUnpublishNCViaCNS401(t *testing.T) {
	wsproxy := fakes.WireserverProxyFake{
		UnpublishNCFunc: func(_ context.Context, _ cns.NetworkContainerParameters, _ []byte) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"401"}`)),
			}, nil
		},
	}
	cleanup := setWireserverProxy(svc, &wsproxy)
	defer cleanup()

	deleteNetworkContainerURL := "http://" + nmagentEndpoint +
		"/machine/plugins/?comp=nmagent&type=NetworkManagement/interfaces/dummyIntf/networkContainers/dummyNCURL/authenticationToken/dummyT/api-version/1/method/DELETE"

	networkContainerID := "ethWebApp"
	networkID := "vnet1"

	joinNetworkURL := "http://" + nmagentEndpoint + "/dummyVnetURL"

	unpublishNCRequest := &cns.UnpublishNetworkContainerRequest{
		NetworkID:                         networkID,
		NetworkContainerID:                networkContainerID,
		JoinNetworkURL:                    joinNetworkURL,
		DeleteNetworkContainerURL:         deleteNetworkContainerURL,
		DeleteNetworkContainerRequestBody: []byte("{}"),
	}

	var body bytes.Buffer
	err := json.NewEncoder(&body).Encode(unpublishNCRequest)
	if err != nil {
		t.Fatal("error encoding unpublish request: err:", err)
	}

	//nolint:noctx // not important in a test
	req, err := http.NewRequest(http.MethodPost, cns.UnpublishNetworkContainer, &body)
	if err != nil {
		t.Fatal("error submitting unpublish request: err:", err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	var resp cns.UnpublishNetworkContainerResponse
	err = decodeResponse(w, &resp)
	if err != nil {
		t.Fatal("error decoding json: err:", err)
	}

	expCode := types.Success
	if gotCode := resp.Response.ReturnCode; gotCode != expCode {
		t.Error("unexpected return code: got:", gotCode, "exp:", expCode)
	}

	gotStatus := resp.UnpublishStatusCode
	expStatus := http.StatusOK
	if gotStatus != expStatus {
		t.Error("unexpected http status during unpublish: got:", gotStatus, "exp:", expStatus)
	}

	nmaBody := struct {
		StatusCode string `json:"httpStatusCode"`
	}{}
	err = json.Unmarshal(resp.UnpublishResponseBody, &nmaBody)
	if err != nil {
		t.Fatal("error decoding UnpublishResponseBody as JSON: err:", err)
	}

	gotBodyStatus, err := strconv.Atoi(nmaBody.StatusCode)
	if err != nil {
		t.Fatal("error parsing NMAgent body status code as an integer: err:", err)
	}

	expBodyStatus := http.StatusUnauthorized
	if gotBodyStatus != expBodyStatus {
		t.Errorf("mismatch between expected NMAgent status code (%d) and NMAgent body status code (%d)\n", expBodyStatus, gotBodyStatus)
	}
}

func TestUnpublishNCWithRNCPublisherJoinsSubnet(t *testing.T) {
	const (
		networkID          = "vnet-rnc-unpublish"
		subnetName         = "subnet-rnc-unpublish"
		networkContainerID = "nc-rnc-unpublish"
	)

	var (
		joinSubnetCalls int
		unpublishCalls  int
	)

	wsproxy := fakes.WireserverProxyFake{
		JoinSubnetFunc: func(context.Context, string, string, cns.NetworkContainerParameters) (*http.Response, error) {
			joinSubnetCalls++
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
			}, nil
		},
		UnpublishNCFunc: func(_ context.Context, _ cns.NetworkContainerParameters, _ []byte) (*http.Response, error) {
			unpublishCalls++
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
			}, nil
		},
	}

	cleanup := setWireserverProxy(svc, &wsproxy)
	t.Cleanup(cleanup)

	deleteNetworkContainerURL := "http://" + nmagentEndpoint +
		"/machine/plugins/?comp=nmagent&type=NetworkManagement/interfaces/dummyIntf/networkContainers/dummyNCURL/authenticationToken/dummyT/api-version/1/method/DELETE"
	unpublishNCRequest := &cns.UnpublishNetworkContainerRequest{
		NetworkID:                         networkID,
		SubnetName:                        subnetName,
		UseRNCPublisher:                   true,
		NetworkContainerID:                networkContainerID,
		JoinNetworkURL:                    "http://" + nmagentEndpoint + "/dummyVnetURL",
		DeleteNetworkContainerURL:         deleteNetworkContainerURL,
		DeleteNetworkContainerRequestBody: []byte(`{"azrEnabled":true}`),
	}

	for i := 0; i < 2; i++ {
		body := encodeRequestBody(t, unpublishNCRequest)

		//nolint:noctx // not needed in test
		req, err := http.NewRequest(http.MethodPost, cns.UnpublishNetworkContainer, &body)
		require.NoError(t, err)

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		var resp cns.UnpublishNetworkContainerResponse
		err = decodeResponse(w, &resp)
		require.NoError(t, err)
		require.Equal(t, types.Success, resp.Response.ReturnCode)
	}

	require.Equal(t, 2, joinSubnetCalls)
	require.Equal(t, 2, unpublishCalls)
}

func TestUnpublishNCAlwaysJoinsVNet(t *testing.T) {
	const networkID = "vnet-rnc-unpublish-always-joins"

	var rncJoinCalls int
	wsproxy := fakes.WireserverProxyFake{
		JoinNetworkFunc: func(_ context.Context, _ string, useRNCPublisher bool) (*http.Response, error) {
			require.True(t, useRNCPublisher)
			rncJoinCalls++
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
			}, nil
		},
		JoinSubnetFunc: func(context.Context, string, string, cns.NetworkContainerParameters) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
			}, nil
		},
		UnpublishNCFunc: func(_ context.Context, _ cns.NetworkContainerParameters, _ []byte) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
			}, nil
		},
	}

	cleanup := setWireserverProxy(svc, &wsproxy)
	t.Cleanup(cleanup)

	deleteNetworkContainerURL := "http://" + nmagentEndpoint +
		"/machine/plugins/?comp=nmagent&type=NetworkManagement/interfaces/dummyIntf/networkContainers/dummyNCURL/authenticationToken/dummyT/api-version/1/method/DELETE"
	unpublishNCRequest := &cns.UnpublishNetworkContainerRequest{
		NetworkID:                         networkID,
		SubnetName:                        "subnet-rnc-unpublish-always-joins",
		UseRNCPublisher:                   true,
		NetworkContainerID:                "nc-rnc-unpublish-always-joins",
		JoinNetworkURL:                    "http://" + nmagentEndpoint + "/dummyVnetURL",
		DeleteNetworkContainerURL:         deleteNetworkContainerURL,
		DeleteNetworkContainerRequestBody: []byte("\"\"\n"),
	}

	body := encodeRequestBody(t, unpublishNCRequest)
	//nolint:noctx // not needed in test
	req, err := http.NewRequest(http.MethodPost, cns.UnpublishNetworkContainer, &body)
	require.NoError(t, err)

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	var resp cns.UnpublishNetworkContainerResponse
	err = decodeResponse(w, &resp)
	require.NoError(t, err)
	require.Equal(t, types.Success, resp.Response.ReturnCode)
	require.Equal(t, 1, rncJoinCalls)
}

func TestUnpublishNCWithRNCPublisherDisabledSkipsSubnetJoin(t *testing.T) {
	var (
		joinSubnetCalls int
		unpublishCalls  int
	)

	wsproxy := fakes.WireserverProxyFake{
		JoinSubnetFunc: func(context.Context, string, string, cns.NetworkContainerParameters) (*http.Response, error) {
			joinSubnetCalls++
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
			}, nil
		},
		UnpublishNCFunc: func(_ context.Context, _ cns.NetworkContainerParameters, _ []byte) (*http.Response, error) {
			unpublishCalls++
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
			}, nil
		},
	}

	cleanup := setWireserverProxy(svc, &wsproxy)
	t.Cleanup(cleanup)

	deleteNetworkContainerURL := "http://" + nmagentEndpoint +
		"/machine/plugins/?comp=nmagent&type=NetworkManagement/interfaces/dummyIntf/networkContainers/dummyNCURL/authenticationToken/dummyT/api-version/1/method/DELETE"
	unpublishNCRequest := &cns.UnpublishNetworkContainerRequest{
		NetworkID:                         "vnet-rnc-disabled-unpublish",
		SubnetName:                        "subnet-rnc-disabled-unpublish",
		UseRNCPublisher:                   false,
		NetworkContainerID:                "nc-rnc-disabled-unpublish",
		JoinNetworkURL:                    "http://" + nmagentEndpoint + "/dummyVnetURL",
		DeleteNetworkContainerURL:         deleteNetworkContainerURL,
		DeleteNetworkContainerRequestBody: []byte(`{"azID":1,"azrEnabled":true}`),
	}

	body := encodeRequestBody(t, unpublishNCRequest)
	//nolint:noctx // not needed in test
	req, err := http.NewRequest(http.MethodPost, cns.UnpublishNetworkContainer, &body)
	require.NoError(t, err)

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	var resp cns.UnpublishNetworkContainerResponse
	err = decodeResponse(w, &resp)
	require.NoError(t, err)
	require.Equal(t, types.Success, resp.Response.ReturnCode)
	require.Zero(t, joinSubnetCalls)
	require.Equal(t, 1, unpublishCalls)
}

func TestUnpublishNCWithRNCPublisherDoesNotProbeNMAgentSupport(t *testing.T) {
	tests := []struct {
		name          string
		supportedAPIs func(context.Context) ([]string, error)
	}{
		{
			name: "rnc api not advertised",
			supportedAPIs: func(context.Context) ([]string, error) {
				return []string{GetHomeAzAPIName}, nil
			},
		},
		{
			name: "supported apis query fails",
			supportedAPIs: func(context.Context) ([]string, error) {
				return nil, errors.New("nmagent unreachable")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var nmaSupportChecks int
			cleanupNMA := setMockNMAgent(svc, &fakes.NMAgentClientFake{
				SupportedAPIsF: func(ctx context.Context) ([]string, error) {
					nmaSupportChecks++
					return tt.supportedAPIs(ctx)
				},
			})
			t.Cleanup(cleanupNMA)

			var (
				joinSubnetCalls int
				unpublishCalls  int
			)

			wsproxy := fakes.WireserverProxyFake{
				JoinNetworkFunc: func(_ context.Context, _ string, useRNCPublisher bool) (*http.Response, error) {
					require.True(t, useRNCPublisher)
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
					}, nil
				},
				JoinSubnetFunc: func(context.Context, string, string, cns.NetworkContainerParameters) (*http.Response, error) {
					joinSubnetCalls++
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
					}, nil
				},
				UnpublishNCFunc: func(_ context.Context, _ cns.NetworkContainerParameters, _ []byte) (*http.Response, error) {
					unpublishCalls++
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
					}, nil
				},
			}

			cleanup := setWireserverProxy(svc, &wsproxy)
			t.Cleanup(cleanup)

			deleteNetworkContainerURL := "http://" + nmagentEndpoint +
				"/machine/plugins/?comp=nmagent&type=NetworkManagement/interfaces/dummyIntf/networkContainers/dummyNCURL/authenticationToken/dummyT/api-version/1/method/DELETE"
			unpublishNCRequest := &cns.UnpublishNetworkContainerRequest{
				NetworkID:                         "vnet-rnc-unsupported-unpublish",
				SubnetName:                        "subnet-rnc-unsupported-unpublish",
				UseRNCPublisher:                   true,
				NetworkContainerID:                "nc-rnc-unsupported-unpublish",
				JoinNetworkURL:                    "http://" + nmagentEndpoint + "/dummyVnetURL",
				DeleteNetworkContainerURL:         deleteNetworkContainerURL,
				DeleteNetworkContainerRequestBody: []byte(`{"azID":1,"azrEnabled":true}`),
			}

			body := encodeRequestBody(t, unpublishNCRequest)
			//nolint:noctx // not needed in test
			req, err := http.NewRequest(http.MethodPost, cns.UnpublishNetworkContainer, &body)
			require.NoError(t, err)

			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)

			var resp cns.UnpublishNetworkContainerResponse
			err = decodeResponse(w, &resp)
			require.NoError(t, err)
			require.Equal(t, types.Success, resp.Response.ReturnCode)
			require.Equal(t, 1, joinSubnetCalls)
			require.Equal(t, 1, unpublishCalls)
			require.Zero(t, nmaSupportChecks)
		})
	}
}

func TestUnpublishNCWithRNCPublisherEmptySubnetNameRejected(t *testing.T) {
	var (
		joinSubnetCalls int
		unpublishCalls  int
	)

	wsproxy := fakes.WireserverProxyFake{
		JoinSubnetFunc: func(context.Context, string, string, cns.NetworkContainerParameters) (*http.Response, error) {
			joinSubnetCalls++
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
			}, nil
		},
		UnpublishNCFunc: func(context.Context, cns.NetworkContainerParameters, []byte) (*http.Response, error) {
			unpublishCalls++
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
			}, nil
		},
	}

	cleanup := setWireserverProxy(svc, &wsproxy)
	t.Cleanup(cleanup)

	deleteNetworkContainerURL := "http://" + nmagentEndpoint +
		"/machine/plugins/?comp=nmagent&type=NetworkManagement/interfaces/dummyIntf/networkContainers/dummyNCURL/authenticationToken/dummyT/api-version/1/method/DELETE"
	unpublishNCRequest := &cns.UnpublishNetworkContainerRequest{
		NetworkID:                         "vnet-rnc-empty-subnet-unpublish",
		SubnetName:                        "",
		UseRNCPublisher:                   true,
		NetworkContainerID:                "nc-rnc-empty-subnet-unpublish",
		JoinNetworkURL:                    "http://" + nmagentEndpoint + "/dummyVnetURL",
		DeleteNetworkContainerURL:         deleteNetworkContainerURL,
		DeleteNetworkContainerRequestBody: []byte(`{"azID":1,"azrEnabled":true}`),
	}

	body := encodeRequestBody(t, unpublishNCRequest)
	//nolint:noctx // not needed in test
	req, err := http.NewRequest(http.MethodPost, cns.UnpublishNetworkContainer, &body)
	require.NoError(t, err)

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Zero(t, joinSubnetCalls)
	require.Zero(t, unpublishCalls)
}

func TestUnpublishNCWithRNCPublisherSubnetJoinFailure(t *testing.T) {
	var unpublishCalls int

	wsproxy := fakes.WireserverProxyFake{
		JoinSubnetFunc: func(context.Context, string, string, cns.NetworkContainerParameters) (*http.Response, error) {
			return nil, errors.New("subnet join failed")
		},
		UnpublishNCFunc: func(context.Context, cns.NetworkContainerParameters, []byte) (*http.Response, error) {
			unpublishCalls++
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
			}, nil
		},
	}

	cleanup := setWireserverProxy(svc, &wsproxy)
	t.Cleanup(cleanup)

	deleteNetworkContainerURL := "http://" + nmagentEndpoint +
		"/machine/plugins/?comp=nmagent&type=NetworkManagement/interfaces/dummyIntf/networkContainers/dummyNCURL/authenticationToken/dummyT/api-version/1/method/DELETE"
	unpublishNCRequest := &cns.UnpublishNetworkContainerRequest{
		NetworkID:                         "vnet-rnc-unpublish-subnet-failure",
		SubnetName:                        "subnet-rnc-unpublish-subnet-failure",
		UseRNCPublisher:                   true,
		NetworkContainerID:                "nc-rnc-unpublish-subnet-failure",
		JoinNetworkURL:                    "http://" + nmagentEndpoint + "/dummyVnetURL",
		DeleteNetworkContainerURL:         deleteNetworkContainerURL,
		DeleteNetworkContainerRequestBody: []byte(`{"azID":1,"azrEnabled":true}`),
	}

	body := encodeRequestBody(t, unpublishNCRequest)
	//nolint:noctx // not needed in test
	req, err := http.NewRequest(http.MethodPost, cns.UnpublishNetworkContainer, &body)
	require.NoError(t, err)

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	var resp cns.UnpublishNetworkContainerResponse
	err = decodeResponse(w, &resp)
	require.NoError(t, err)
	require.Equal(t, types.SubnetJoinFailed, resp.Response.ReturnCode)
	require.Contains(t, resp.UnpublishErrorStr, "subnet join failed")
	require.Zero(t, unpublishCalls)
}

func TestUnpublishNCWithRNCPublisherSubnetJoinNon200(t *testing.T) {
	var unpublishCalls int
	const subnetJoinStatusCode = http.StatusInternalServerError
	subnetJoinBody := []byte(`{"httpStatusCode":"500"}`)

	wsproxy := fakes.WireserverProxyFake{
		JoinSubnetFunc: func(context.Context, string, string, cns.NetworkContainerParameters) (*http.Response, error) {
			return &http.Response{
				StatusCode: subnetJoinStatusCode,
				Body:       io.NopCloser(bytes.NewBuffer(subnetJoinBody)),
			}, nil
		},
		UnpublishNCFunc: func(context.Context, cns.NetworkContainerParameters, []byte) (*http.Response, error) {
			unpublishCalls++
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewBufferString(`{"httpStatusCode":"200"}`)),
			}, nil
		},
	}

	cleanup := setWireserverProxy(svc, &wsproxy)
	t.Cleanup(cleanup)

	deleteNetworkContainerURL := "http://" + nmagentEndpoint +
		"/machine/plugins/?comp=nmagent&type=NetworkManagement/interfaces/dummyIntf/networkContainers/dummyNCURL/authenticationToken/dummyT/api-version/1/method/DELETE"
	unpublishNCRequest := &cns.UnpublishNetworkContainerRequest{
		NetworkID:                         "vnet-rnc-unpublish-subnet-status-failure",
		SubnetName:                        "subnet-rnc-unpublish-subnet-status-failure",
		UseRNCPublisher:                   true,
		NetworkContainerID:                "nc-rnc-unpublish-subnet-status-failure",
		JoinNetworkURL:                    "http://" + nmagentEndpoint + "/dummyVnetURL",
		DeleteNetworkContainerURL:         deleteNetworkContainerURL,
		DeleteNetworkContainerRequestBody: []byte(`{"azID":1,"azrEnabled":true}`),
	}

	body := encodeRequestBody(t, unpublishNCRequest)
	//nolint:noctx // not needed in test
	req, err := http.NewRequest(http.MethodPost, cns.UnpublishNetworkContainer, &body)
	require.NoError(t, err)

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	var resp cns.UnpublishNetworkContainerResponse
	err = decodeResponse(w, &resp)
	require.NoError(t, err)
	require.Equal(t, types.SubnetJoinFailed, resp.Response.ReturnCode)
	require.Equal(t, subnetJoinStatusCode, resp.UnpublishStatusCode)
	require.Equal(t, subnetJoinBody, resp.UnpublishResponseBody)
	require.Zero(t, unpublishCalls)
}

func unpublishNCViaCNS(networkID, networkContainerID, deleteNetworkContainerURL string, bodyBytes []byte) error {
	joinNetworkURL := "http://" + nmagentEndpoint + "/dummyVnetURL"

	unpublishNCRequest := &cns.UnpublishNetworkContainerRequest{
		NetworkID:                         networkID,
		NetworkContainerID:                networkContainerID,
		JoinNetworkURL:                    joinNetworkURL,
		DeleteNetworkContainerURL:         deleteNetworkContainerURL,
		DeleteNetworkContainerRequestBody: bodyBytes,
	}

	var body bytes.Buffer
	json.NewEncoder(&body).Encode(unpublishNCRequest)
	req, err := http.NewRequest(http.MethodPost, cns.UnpublishNetworkContainer, &body)
	if err != nil {
		return fmt.Errorf("Failed to create unpublish request %w", err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	var resp cns.UnpublishNetworkContainerResponse
	err = decodeResponse(w, &resp)
	if err != nil {
		return fmt.Errorf("error decoding json: err: %w", err)
	}

	if resp.Response.ReturnCode != 0 {
		// nolint:goerr113 // this is okay in a test:
		return fmt.Errorf("UnpublishNetworkContainer failed with response %+v: err: %w", resp, err)
	}

	code := resp.UnpublishStatusCode
	if code != http.StatusOK {
		// nolint:goerr113 // this is okay in a test:
		return fmt.Errorf("unsuccessful NMAgent response: status code %d", code)
	}

	nmaBody := struct {
		StatusCode string `json:"httpStatusCode"`
	}{}
	err = json.Unmarshal(resp.UnpublishResponseBody, &nmaBody)
	if err != nil {
		return fmt.Errorf("unmarshaling NMAgent response body: %w", err)
	}

	bodyCode, err := strconv.Atoi(nmaBody.StatusCode)
	if err != nil {
		return fmt.Errorf("parsing NMAgent body status code as an integer: %w", err)
	}

	if bodyCode != code {
		// nolint:goerr113 // this is okay in a test:
		return fmt.Errorf("mismatch between NMAgent status code (%d) and NMAgent body status code (%d)", code, bodyCode)
	}

	return nil
}

func TestNmAgentSupportedApisHandler(t *testing.T) {
	fmt.Println("Test: nmAgentSupportedApisHandler")

	var (
		err        error
		req        *http.Request
		nmAgentReq cns.NmAgentSupportedApisRequest
		body       bytes.Buffer
	)

	json.NewEncoder(&body).Encode(nmAgentReq)
	req, err = http.NewRequest(http.MethodGet, cns.NmAgentSupportedApisPath, &body)
	if err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	var nmAgentSupportedApisResponse cns.NmAgentSupportedApisResponse

	err = decodeResponse(w, &nmAgentSupportedApisResponse)
	if err != nil || nmAgentSupportedApisResponse.Response.ReturnCode != 0 {
		t.Errorf("nmAgentSupportedApisHandler failed with response %+v", nmAgentSupportedApisResponse)
	}

	// Since we are testing the NMAgent API in internalapi_test, we will skip POST call
	// and test other paths
	fmt.Printf("nmAgentSupportedApisHandler Responded with %+v\n", nmAgentSupportedApisResponse)
}

func TestNMAgentNCListHandler(t *testing.T) {
	fmt.Println("Test: nmAgentNCListHandler")

	setEnv(t)
	errSetOrch := setOrchestratorType(t, cns.Kubernetes)
	if errSetOrch != nil {
		t.Fatalf("TestNMAgentNCListHandler failed with error:%+v", errSetOrch)
	}

	mnma := &fakes.NMAgentClientFake{}
	cleanupNMA := setMockNMAgent(svc, mnma)
	defer cleanupNMA()

	wsproxy := fakes.WireserverProxyFake{}
	cleanupWSP := setWireserverProxy(svc, &wsproxy)
	defer cleanupWSP()

	params := createOrUpdateNetworkContainerParams{
		ncID:         "f47ac10b-58cc-0372-8567-0e02b2c3d475", // random guid
		ncIP:         "11.0.0.5",
		ncType:       cns.AzureContainerInstance,
		ncVersion:    "0",
		vnetID:       "vnet1",
		podName:      "testpod",
		podNamespace: "testpodnamespace",
	}

	err := createNC(params)
	if err != nil {
		t.Fatal("error creating NC: err:", err)
	}

	mnma.GetNCVersionListF = func(_ context.Context) (nmagent.NCVersionList, error) {
		return nmagent.NCVersionList{
			Containers: []nmagent.NCVersion{
				{
					// Must set it as params.ncID without cns.SwiftPrefix to mock real nmagent nc format.
					NetworkContainerID: params.ncID,
					Version:            params.ncVersion,
				},
			},
		}, nil
	}

	// test CNS' new GET /ncList API
	var req *http.Request
	req, err = http.NewRequestWithContext(context.TODO(), http.MethodGet, cns.NMAgentGetNCListAPIPath, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	var nmAgentNCListResponse cns.NCListResponse

	err = decodeResponse(w, &nmAgentNCListResponse)
	if err != nil || nmAgentNCListResponse.Response.ReturnCode != 0 {
		t.Errorf("nmAgentNCListHandler failed with response %+v", nmAgentNCListResponse)
	}

	fmt.Printf("nmAgentNCListHandler responded with %+v\n", nmAgentNCListResponse)
	require.Equal(t, params.ncID, nmAgentNCListResponse.NCList[0])
}

// Testing GetHomeAz API handler, return UnsupportedVerb if http method is not supported
func TestGetHomeAz_UnsupportedHttpMethod(t *testing.T) {
	req, err := http.NewRequestWithContext(context.TODO(), http.MethodPost, cns.GetHomeAz, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	var getHomeAzResponse cns.GetHomeAzResponse
	err = decodeResponse(w, &getHomeAzResponse)
	if err != nil && getHomeAzResponse.Response.ReturnCode != types.UnsupportedVerb {
		t.Errorf("GetHomeAz not failing to unsupported http method with response %+v", getHomeAzResponse)
	}
	logger.Printf("GetHomeAz Responded with %+v\n", getHomeAzResponse)
}

func TestCreateHostNCApipaEndpointEnabledByDefault(t *testing.T) {
	fmt.Println("Test: createHostNCApipaEndpoint enabled by default (preserves existing behavior)")

	var (
		err           error
		req           *http.Request
		createHostReq cns.CreateHostNCApipaEndpointRequest
		body          bytes.Buffer
	)

	// Ensure the kill switch is off for this test, regardless of what other tests set.
	svc.SetOption(acncommon.OptDisableHostNCApipaEndpointAPIs, false)

	json.NewEncoder(&body).Encode(createHostReq)
	req, err = http.NewRequest(http.MethodPost, cns.CreateHostNCApipaEndpointPath, &body)
	if err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	var createHostNCApipaEndpointResponse cns.CreateHostNCApipaEndpointResponse

	err = decodeResponse(w, &createHostNCApipaEndpointResponse)
	if err != nil || createHostNCApipaEndpointResponse.Response.ReturnCode != types.UnknownContainerID {
		t.Errorf("createHostNCApipaEndpoint should be enabled by default, got response %+v", createHostNCApipaEndpointResponse)
	}

	fmt.Printf("createHostNCApipaEndpoint Responded with %+v\n", createHostNCApipaEndpointResponse)
}

func TestHostNCApipaEndpointAPIsDisabled(t *testing.T) {
	svc.SetOption(acncommon.OptDisableHostNCApipaEndpointAPIs, true)
	defer svc.SetOption(acncommon.OptDisableHostNCApipaEndpointAPIs, false)

	tests := []struct {
		name    string
		path    string
		request any
		wantMsg string
	}{
		{
			name:    "create",
			path:    cns.CreateHostNCApipaEndpointPath,
			request: cns.CreateHostNCApipaEndpointRequest{NetworkContainerID: "nc"},
			wantMsg: "createHostNCApipaEndpoint API is disabled",
		},
		{
			name:    "delete",
			path:    cns.DeleteHostNCApipaEndpointPath,
			request: cns.DeleteHostNCApipaEndpointRequest{NetworkContainerID: "nc"},
			wantMsg: "deleteHostNCApipaEndpoint API is disabled",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var body bytes.Buffer
			if err := json.NewEncoder(&body).Encode(tt.request); err != nil { //nolint:musttag // request types use their existing Go field names as JSON keys
				t.Fatal(err)
			}
			req, err := http.NewRequestWithContext(context.TODO(), http.MethodPost, tt.path, &body)
			if err != nil {
				t.Fatal(err)
			}

			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)

			var resp struct{ Response cns.Response }
			if err := decodeResponse(w, &resp); err != nil {
				t.Fatal(err)
			}
			if resp.Response.ReturnCode != types.InvalidRequest || resp.Response.Message != tt.wantMsg {
				t.Errorf("expected %s to be disabled, got response %+v", tt.path, resp.Response)
			}
		})
	}
}

// TestCreateHostNCApipaEndpointRejectsStoredInvalidLocalIPConfiguration guards against the API trusting
// an already-persisted CreateNetworkContainerRequest without re-validating it. A network container can
// end up in CNS's in-memory/on-disk goal state with a malformed LocalIPConfiguration (e.g. written by an
// older CNS build that predates input validation, or restored from a state file that is never
// re-validated on load), so CreateHostNCApipaEndpoint must reject it rather than passing it straight to
// the downstream HNS endpoint setup.
func TestCreateHostNCApipaEndpointRejectsStoredInvalidLocalIPConfiguration(t *testing.T) {
	fmt.Println("Test: createHostNCApipaEndpoint rejects stored invalid LocalIPConfiguration")

	const ncID = "11111111-2222-3333-4444-555555555555"

	svc.Lock()
	if svc.state.ContainerStatus == nil {
		svc.state.ContainerStatus = make(map[string]containerstatus)
	}
	svc.state.ContainerStatus[ncID] = containerstatus{
		ID: ncID,
		CreateNetworkContainerRequest: cns.CreateNetworkContainerRequest{
			NetworkContainerid:         ncID,
			AllowNCToHostCommunication: true,
			LocalIPConfiguration: cns.IPConfiguration{
				GatewayIPAddress: invalidStoredGatewayIP,
			},
		},
	}
	svc.Unlock()
	defer func() {
		svc.Lock()
		delete(svc.state.ContainerStatus, ncID)
		svc.Unlock()
	}()

	body := encodeRequestBody(t, cns.CreateHostNCApipaEndpointRequest{NetworkContainerID: ncID})
	req, err := http.NewRequestWithContext(context.TODO(), http.MethodPost, cns.CreateHostNCApipaEndpointPath, &body)
	if err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	var createHostNCApipaEndpointResponse cns.CreateHostNCApipaEndpointResponse

	err = decodeResponse(w, &createHostNCApipaEndpointResponse)
	if err != nil || createHostNCApipaEndpointResponse.Response.ReturnCode != types.InvalidRequest {
		t.Errorf("createHostNCApipaEndpoint should reject a stored invalid LocalIPConfiguration, got response %+v", createHostNCApipaEndpointResponse)
	}
}

// TestCreateHostNCApipaEndpointAcceptsStoredNonUUIDNetworkContainerID guards against re-introducing a
// regression where re-validating the stored request with the full CreateNetworkContainerRequest.Validate()
// (which enforces NC ID UUID formatting) would incorrectly reject legitimately-stored NCs whose ID does
// not satisfy that stricter rule, such as the internally-created NodeSubnet NC
// (cns/nodesubnet.NodeSubnetNCID is not a valid UUID). CreateHostNCApipaEndpoint must only validate the
// LocalIPConfiguration address fields it actually consumes, not the full request.
func TestCreateHostNCApipaEndpointAcceptsStoredNonUUIDNetworkContainerID(t *testing.T) {
	fmt.Println("Test: createHostNCApipaEndpoint accepts a stored non-UUID NetworkContainerID")

	ncID := nodesubnet.NodeSubnetNCID

	svc.Lock()
	if svc.state.ContainerStatus == nil {
		svc.state.ContainerStatus = make(map[string]containerstatus)
	}
	svc.state.ContainerStatus[ncID] = containerstatus{
		ID: ncID,
		CreateNetworkContainerRequest: cns.CreateNetworkContainerRequest{
			NetworkContainerid: ncID,
			// Both communication flags are left false so a request that gets past validation is
			// rejected by the "not supported" flag check below, rather than calling into the real
			// hnsclient.CreateHostNCApipaEndpoint (HNS) implementation. That keeps this test
			// deterministic and independent of whatever shared APIPA network state happens to exist
			// on the machine running it.
			LocalIPConfiguration: cns.IPConfiguration{
				GatewayIPAddress: validLocalGatewayIP,
			},
		},
	}
	svc.Unlock()
	defer func() {
		svc.Lock()
		delete(svc.state.ContainerStatus, ncID)
		svc.Unlock()
	}()

	body := encodeRequestBody(t, cns.CreateHostNCApipaEndpointRequest{NetworkContainerID: ncID})
	req, err := http.NewRequestWithContext(context.TODO(), http.MethodPost, cns.CreateHostNCApipaEndpointPath, &body)
	if err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	var createHostNCApipaEndpointResponse cns.CreateHostNCApipaEndpointResponse

	err = decodeResponse(w, &createHostNCApipaEndpointResponse)
	if err != nil {
		t.Fatal(err)
	}
	// The response code alone (types.InvalidRequest) is ambiguous: both a failed Validate() and the
	// "not supported" flag check below it return that same code. Assert the specific "not supported"
	// message instead, which can only be reached once LocalIPConfiguration passed validation.
	wantMessage := "HostNCApipaEndpoint creation is not supported unless " +
		"AllowNCToHostCommunication or AllowHostToNCCommunication is set to true"
	if createHostNCApipaEndpointResponse.Response.Message != wantMessage {
		t.Errorf("createHostNCApipaEndpoint should not reject a stored request solely for having a non-UUID NetworkContainerID, got response %+v", createHostNCApipaEndpointResponse)
	}
}

// TestNCIDCaseInSensitive() tests NCID case insensitive that either uppercase or lowercase NCID should be accepted
// get the ncVersionList with nc GUID as lower case and when looking up if the ncid is present in ncVersionList,
// convert it to lowercase and then check if Vfp programming completes
func TestNCIDCaseInSensitive(t *testing.T) {
	setEnv(t)
	err := setOrchestratorType(t, cns.Kubernetes)
	if err != nil {
		t.Fatalf("TestNCIDCaseSensitive failed with error:%+v", err)
	}

	// add a list of NCIDs with upper-case NCID, lower-case NCID, upper-case cns-managed mode NCID and lower-case cns-managed mode NCID
	ncids := []string{
		"Swift_89063DBF-AA31-4BFC-9663-3842A361F189", "Swift_f5750a6e-f05a-11ed-a05b-0242ac120003",
		"17289C8E-F05B-11ED-A05B-0242AC120003", "0f6d764a-f05b-11ed-a05b-0242ac120003",
	}

	ncVersionList := map[string]string{}
	// add lower-case NCIDs to ncVersionList
	for _, ncid := range ncids {
		ncVersionList[strings.TrimPrefix(lowerCaseNCGuid(ncid), cns.SwiftPrefix)] = "1"
	}

	for _, ncid := range ncids {
		_, returnCode, errMsg := svc.isNCWaitingForUpdate("0", ncid, ncVersionList)
		// verify if Vfp programming completes with all types of incoming NCIDs
		if returnCode != types.NetworkContainerVfpProgramComplete {
			t.Fatalf("failed to verify TestNCIDCaseInSensitive for ncid %s due to %s", ncid, errMsg)
		}
	}
}

func TestGetAllNetworkContainers(t *testing.T) {
	setEnv(t)
	err := setOrchestratorType(t, cns.Kubernetes)
	if err != nil {
		t.Fatalf("TestGetAllNetworkContainers failed with error:%+v", err)
	}

	for i := 0; i < len(ncParams); i++ {
		err = createOrUpdateNetworkContainerWithParams(ncParams[i])
		if err != nil {
			t.Fatalf("createOrUpdateNetworkContainerWithParams failed with error:%+v", err)
		}
	}

	_, err = getAllNetworkContainers(t, ncParams)
	if err != nil {
		t.Fatalf("TestGetAllNetworkContainers failed with error:%+v", err)
	}

	for i := 0; i < len(ncParams); i++ {
		err = deleteNetworkContainerWithParams(ncParams[i])
		if err != nil {
			t.Fatalf("createOrUpdateNetworkContainerWithParams failed with error:%+v", err)
		}
	}
}

func getAllNetworkContainers(t *testing.T, ncParams []createOrUpdateNetworkContainerParams) (ncResponses cns.GetAllNetworkContainersResponse, err error) {
	req, err := http.NewRequestWithContext(context.TODO(), http.MethodGet, cns.NetworkContainersURLPath, http.NoBody)
	if err != nil {
		return cns.GetAllNetworkContainersResponse{}, fmt.Errorf("GetNetworkContainers failed with error: %w", err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	var resp cns.GetAllNetworkContainersResponse
	err = decodeResponse(w, &resp)
	if err != nil || resp.Response.ReturnCode != types.Success || len(resp.NetworkContainers) != len(ncParams) {
		return cns.GetAllNetworkContainersResponse{}, errors.Wrapf(err, "GetNetworkContainers failed with response %+v", resp)
	}

	// If any NC in response is not found in ncParams, it means get all NCs failed
	for i := 0; i < len(ncParams); i++ {
		if !contains(resp.NetworkContainers, cns.SwiftPrefix+ncParams[i].ncID) {
			return cns.GetAllNetworkContainersResponse{}, errMismatchedNCs
		}
	}

	t.Logf("GetNetworkContainers succeeded with response: %+v", resp)
	return resp, nil
}

// invalidStoredGatewayIP is a malformed LocalIPConfiguration gateway as it could appear in restored state.
const invalidStoredGatewayIP = "169.254.0.1; calc.exe"

func TestGetAllNetworkContainersRejectsStoredInvalidLocalIPConfiguration(t *testing.T) {
	const ncID = "11111111-2222-3333-4444-666666666666"

	svc.Lock()
	if svc.state.ContainerStatus == nil {
		svc.state.ContainerStatus = make(map[string]containerstatus)
	}
	svc.state.ContainerStatus[ncID] = containerstatus{
		ID: ncID,
		CreateNetworkContainerRequest: cns.CreateNetworkContainerRequest{
			NetworkContainerid: ncID,
			LocalIPConfiguration: cns.IPConfiguration{
				GatewayIPAddress: invalidStoredGatewayIP,
			},
		},
	}
	svc.Unlock()
	defer func() {
		svc.Lock()
		delete(svc.state.ContainerStatus, ncID)
		svc.Unlock()
	}()

	req, err := http.NewRequestWithContext(context.TODO(), http.MethodGet, cns.NetworkContainersURLPath, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	var resp cns.GetAllNetworkContainersResponse
	if err := decodeResponse(w, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Response.ReturnCode != types.InvalidRequest || !strings.Contains(resp.Response.Message, ncID) {
		t.Errorf("expected InvalidRequest naming %s, got %+v", ncID, resp.Response)
	}
	found := false
	for i := range resp.NetworkContainers {
		if resp.NetworkContainers[i].NetworkContainerID == ncID {
			found = true
			if resp.NetworkContainers[i].Response.ReturnCode != types.InvalidRequest {
				t.Errorf("expected NC %s to be marked InvalidRequest, got %+v", ncID, resp.NetworkContainers[i].Response)
			}
		}
	}
	if !found {
		t.Errorf("expected NC %s in response", ncID)
	}

	svc.RLock()
	stored := svc.state.ContainerStatus[ncID].CreateNetworkContainerRequest.LocalIPConfiguration.GatewayIPAddress
	svc.RUnlock()
	if stored != invalidStoredGatewayIP {
		t.Errorf("expected persisted state to be unchanged, got %q", stored)
	}
}

func TestPostNetworkContainers(t *testing.T) {
	setEnv(t)
	err := setOrchestratorType(t, cns.Kubernetes)
	if err != nil {
		t.Fatalf("TestPostNetworkContainers failed with error:%+v", err)
	}

	err = postAllNetworkContainers(t, ncParams)
	if err != nil {
		t.Fatalf("Failed to save all network containers due to error: %+v", err)
	}

	_, err = getAllNetworkContainers(t, ncParams)
	if err != nil {
		t.Fatalf("TestPostNetworkContainers failed with error:%+v", err)
	}

	for i := 0; i < len(ncParams); i++ {
		err = deleteNetworkContainerWithParams(ncParams[i])
		if err != nil {
			t.Fatalf("TestPostNetworkContainers failed with error:%+v", err)
		}
	}
}

func postAllNetworkContainers(t *testing.T, ncParams []createOrUpdateNetworkContainerParams) error {
	var ipConfig cns.IPConfiguration
	ipConfig.DNSServers = []string{"8.8.8.8", "8.8.4.4"}
	ipConfig.GatewayIPAddress = "11.0.0.1"
	podInfo := cns.KubernetesPodInfo{PodName: "testpod", PodNamespace: "testpodnamespace"}
	ctx, err := json.Marshal(podInfo)
	if err != nil {
		return fmt.Errorf("postAllNetworkContainers failed with error: %w", err)
	}
	createReq := make([]cns.CreateNetworkContainerRequest, len(ncParams))
	postReq := cns.PostNetworkContainersRequest{CreateNetworkContainerRequests: createReq}

	for i := 0; i < len(ncParams); i++ {
		var ipSubnet cns.IPSubnet
		ipSubnet.IPAddress = ncParams[i].ncIP
		ipSubnet.PrefixLength = 24
		ipConfig.IPSubnet = ipSubnet

		postReq.CreateNetworkContainerRequests[i] = cns.CreateNetworkContainerRequest{
			Version:                    ncParams[i].ncVersion,
			NetworkContainerType:       ncParams[i].ncType,
			NetworkContainerid:         cns.SwiftPrefix + ncParams[i].ncID,
			OrchestratorContext:        ctx,
			IPConfiguration:            ipConfig,
			IPv6Configuration:          ncParams[i].ipv6Config,
			PrimaryInterfaceIdentifier: "11.0.0.7",
		}
	}

	var body bytes.Buffer
	err = json.NewEncoder(&body).Encode(postReq)
	if err != nil {
		return fmt.Errorf("postAllNetworkContainers failed with error: %w", err)
	}

	req, err := http.NewRequestWithContext(context.TODO(), http.MethodPost, cns.NetworkContainersURLPath, &body)
	if err != nil {
		return fmt.Errorf("postAllNetworkContainers failed with error: %w", err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	var resp cns.PostNetworkContainersResponse
	err = decodeResponse(w, &resp)

	if err != nil || resp.Response.ReturnCode != types.Success {
		return fmt.Errorf("post Network Containers failed with response %+v: %w", resp, err)
	}
	t.Logf("Post Network Containers succeeded with response %+v\n", resp)

	return nil
}

func setOrchestratorType(t *testing.T, orchestratorType string) error {
	var body bytes.Buffer

	info := &cns.SetOrchestratorTypeRequest{OrchestratorType: orchestratorType}

	json.NewEncoder(&body).Encode(info)

	req, err := http.NewRequest(http.MethodPost, cns.SetOrchestratorType, &body)
	if err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	var resp cns.Response
	err = decodeResponse(w, &resp)
	fmt.Printf("Raw response: %+v", w.Body)
	if err != nil || resp.ReturnCode != 0 {
		t.Errorf("setOrchestratorType failed with response %+v Err:%+v", resp, err)
		t.Fatal(err)
	} else {
		fmt.Printf("setOrchestratorType passed with response %+v Err:%+v", resp, err)
	}

	fmt.Printf("setOrchestratorType succeeded with response %+v\n", resp)
	return nil
}

func createOrUpdateNetworkContainerWithParams(params createOrUpdateNetworkContainerParams) error {
	var body bytes.Buffer
	var ipConfig cns.IPConfiguration
	ipConfig.DNSServers = []string{"8.8.8.8", "8.8.4.4"}
	ipConfig.GatewayIPAddress = "11.0.0.1"
	var ipSubnet cns.IPSubnet
	ipSubnet.IPAddress = params.ncIP
	ipSubnet.PrefixLength = 24
	ipConfig.IPSubnet = ipSubnet
	podInfo := cns.KubernetesPodInfo{PodName: "testpod", PodNamespace: "testpodnamespace"}
	context, _ := json.Marshal(podInfo)

	info := &cns.CreateNetworkContainerRequest{
		Version:                    params.ncVersion,
		NetworkContainerType:       params.ncType,
		NetworkContainerid:         cns.SwiftPrefix + params.ncID,
		OrchestratorContext:        context,
		IPConfiguration:            ipConfig,
		IPv6Configuration:          params.ipv6Config,
		PrimaryInterfaceIdentifier: "11.0.0.7",
	}

	json.NewEncoder(&body).Encode(info)

	req, err := http.NewRequest(http.MethodPost, cns.CreateOrUpdateNetworkContainer, &body)
	if err != nil {
		return fmt.Errorf("sending post request to CNS create NC: %w", err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	var resp cns.CreateNetworkContainerResponse
	err = decodeResponse(w, &resp)
	fmt.Printf("Raw response: %+v", w.Body)

	if err != nil || resp.Response.ReturnCode != 0 {
		return fmt.Errorf("decoding response: %w", err)
	}
	return nil
}

func deleteNetworkContainerWithParams(params createOrUpdateNetworkContainerParams) error {
	var (
		body bytes.Buffer
		resp cns.DeleteNetworkContainerResponse
	)

	deleteInfo := &cns.DeleteNetworkContainerRequest{
		NetworkContainerid: cns.SwiftPrefix + params.ncID,
	}

	json.NewEncoder(&body).Encode(deleteInfo)
	req, err := http.NewRequest(http.MethodPost, cns.DeleteNetworkContainer, &body)
	if err != nil {
		return fmt.Errorf("sending post request to delete nc endpoint: %w", err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	err = decodeResponse(w, &resp)
	if err != nil || resp.Response.ReturnCode != 0 {
		return fmt.Errorf("decoding response: %w", err)
	}

	return nil
}

func getNetworkContainerByContext(params createOrUpdateNetworkContainerParams) (cns.GetNetworkContainerResponse, error) {
	var body bytes.Buffer
	var resp cns.GetNetworkContainerResponse
	podInfo := cns.KubernetesPodInfo{PodName: params.podName, PodNamespace: params.podNamespace}

	podInfoBytes, err := json.Marshal(podInfo)
	getReq := &cns.GetNetworkContainerRequest{OrchestratorContext: podInfoBytes}

	json.NewEncoder(&body).Encode(getReq)
	req, err := http.NewRequest(http.MethodPost, cns.GetNetworkContainerByOrchestratorContext, &body)
	if err != nil {
		return cns.GetNetworkContainerResponse{}, fmt.Errorf("sending post request to GetNetworkContainerByOrchestratorContext: %w", err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	err = decodeResponse(w, &resp)
	if err != nil {
		return cns.GetNetworkContainerResponse{}, fmt.Errorf("decoding response: %w", err)
	}

	return resp, nil
}

func getNonExistNetworkContainerByContext(params createOrUpdateNetworkContainerParams) error {
	var body bytes.Buffer
	var resp cns.GetNetworkContainerResponse
	podInfo := cns.KubernetesPodInfo{PodName: params.podName, PodNamespace: params.podNamespace}

	podInfoBytes, err := json.Marshal(podInfo)
	getReq := &cns.GetNetworkContainerRequest{OrchestratorContext: podInfoBytes}

	json.NewEncoder(&body).Encode(getReq)
	req, err := http.NewRequest(http.MethodPost, cns.GetNetworkContainerByOrchestratorContext, &body)
	if err != nil {
		return fmt.Errorf("sending http post to get NC by orchestrator endpoint: %w", err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	err = decodeResponse(w, &resp)
	if err != nil || resp.Response.ReturnCode != types.UnknownContainerID {
		return fmt.Errorf("decoding response: %w", err)
	}

	return nil
}

func expectCNSSuccess(t *testing.T, resp cns.Response) {
	t.Helper()
	if resp.ReturnCode != 0 {
		t.Fatalf("expected success from CNS but received return code %d", resp.ReturnCode)
	}
}

func expectCNSFailure(t *testing.T, resp cns.Response) {
	t.Helper()
	if resp.ReturnCode == 0 {
		t.Fatal("expected failing return code from CNS, but received success (code: 0)")
	}
}

func getInterfaceForContainer(params createOrUpdateNetworkContainerParams) error {
	var body bytes.Buffer
	var resp cns.GetInterfaceForContainerResponse

	getReq := &cns.GetInterfaceForContainerRequest{
		NetworkContainerID: cns.SwiftPrefix + params.ncID,
	}

	json.NewEncoder(&body).Encode(getReq)
	req, err := http.NewRequest(http.MethodPost, cns.GetInterfaceForContainer, &body)
	if err != nil {
		return fmt.Errorf("sending post to get interface for container: %w", err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	err = decodeResponse(w, &resp)
	if err != nil || resp.Response.ReturnCode != 0 {
		return fmt.Errorf("decoding response: %w", err)
	}

	return nil
}

// Decodes service's responses to test requests.
func decodeResponse(w *httptest.ResponseRecorder, response interface{}) error {
	if w.Code != http.StatusOK {
		return fmt.Errorf("Request failed with HTTP error %d", w.Code)
	}

	if w.Result().Body == nil {
		return fmt.Errorf("Response body is empty")
	}

	return json.NewDecoder(w.Body).Decode(&response)
}

func encodeRequestBody(t *testing.T, request any) bytes.Buffer {
	t.Helper()

	var body bytes.Buffer
	err := json.NewEncoder(&body).Encode(request)
	require.NoError(t, err)

	return body
}

func setEnv(t *testing.T) *httptest.ResponseRecorder {
	envRequest := cns.SetEnvironmentRequest{Location: "Azure", NetworkType: "Underlay"}
	envRequestJSON := new(bytes.Buffer)
	json.NewEncoder(envRequestJSON).Encode(envRequest)

	req, err := http.NewRequest(http.MethodPost, cns.V2Prefix+cns.SetEnvironmentPath, envRequestJSON)
	if err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w
}

func startService(serviceConfig common.ServiceConfig, _ configuration.CNSConfig) error {
	// Create the service.
	config := serviceConfig

	// Create the key value fileStore.
	fileStore, err := store.NewJsonFileStore(cnsJsonFileName, processlock.NewMockFileLock(false), nil)
	if err != nil {
		logger.Errorf("Failed to create store file: %s, due to error %v\n", cnsJsonFileName, err)
		return err
	}
	config.Store = fileStore

	nmagentClient := &fakes.NMAgentClientFake{}
	service, err = NewHTTPRestService(&config, &fakes.WireserverClientFake{}, &fakes.WireserverProxyFake{}, &IPtablesProvider{},
		nmagentClient, nil, nil, nil, fakes.NewMockIMDSClient())
	if err != nil {
		return err
	}
	svc = service.(*HTTPRestService)
	svc.Service.Options[acncommon.OptCnsURL] = ""
	svc.Service.Options[acncommon.OptCnsPort] = ""
	svc.Name = "cns-test-server"

	nmagentClient.GetNCVersionListF = func(context.Context) (nmagent.NCVersionList, error) {
		var hostVersionNeedsUpdateContainers []string
		for idx := range svc.state.ContainerStatus {
			hostVersion, err := strconv.Atoi(svc.state.ContainerStatus[idx].HostVersion) //nolint:govet // intentional shadowing
			if err != nil {
				logger.Errorf("Received err when change containerstatus.HostVersion %s to int, err msg %v", svc.state.ContainerStatus[idx].HostVersion, err)
				continue
			}
			dncNcVersion, err := strconv.Atoi(svc.state.ContainerStatus[idx].CreateNetworkContainerRequest.Version)
			if err != nil {
				logger.Errorf("Received err when change nc version %s in containerstatus to int, err msg %v", svc.state.ContainerStatus[idx].CreateNetworkContainerRequest.Version, err)
				continue
			}
			// host NC version is the NC version from NMAgent, if it's smaller than NC version from DNC, then append it to indicate it needs update.
			if hostVersion < dncNcVersion {
				hostVersionNeedsUpdateContainers = append(hostVersionNeedsUpdateContainers, svc.state.ContainerStatus[idx].ID)
			} else if hostVersion > dncNcVersion {
				logger.Errorf("NC version from NMAgent is larger than DNC, NC version from NMAgent is %d, NC version from DNC is %d", hostVersion, dncNcVersion)
			}
		}
		resp := nmagent.NCVersionList{
			Containers: []nmagent.NCVersion{},
		}
		for _, cs := range hostVersionNeedsUpdateContainers {
			resp.Containers = append(resp.Containers, nmagent.NCVersion{Version: "0", NetworkContainerID: cs})
		}
		return resp, nil
	}

	if service != nil {
		// Create empty azure-cns.json. CNS should start successfully by deleting this file
		file, _ := os.Create(cnsJsonFileName)
		file.Close()

		// mock localhost as primary interface IP
		config.Server.PrimaryInterfaceIP = "localhost"

		err = service.Init(&config)
		if err != nil {
			logger.Errorf("Failed to Init CNS, err:%v.\n", err)
			return err
		}

		err = service.Start(&config)
		if err != nil {
			logger.Errorf("Failed to start CNS, err:%v.\n", err)
			return err
		}

		if _, err := os.Stat(cnsJsonFileName); err == nil || !os.IsNotExist(err) {
			logger.Errorf("Failed to remove empty CNS state file: %s, err:%v", cnsJsonFileName, err)
			return err
		}
	}

	// Get the internal http mux as test hook.
	mux = service.(*HTTPRestService).Listener.GetMux()

	return nil
}

func contains(networkContainers []cns.GetNetworkContainerResponse, str string) bool {
	for i := 0; i < len(networkContainers); i++ {
		if networkContainers[i].NetworkContainerID == str {
			return true
		}
	}
	return false
}

// Testing GetVMUniqueID API handler with success
func TestGetVMUniqueIDSuccess(t *testing.T) {
	req, err := http.NewRequestWithContext(context.TODO(), http.MethodGet, cns.GetVMUniqueID, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	var vmIDResp cns.GetVMUniqueIDResponse
	err = decodeResponse(w, &vmIDResp)
	require.NoError(t, err)
	assert.Equal(t, types.Success, vmIDResp.Response.ReturnCode)
	assert.Equal(t, "55b8499d-9b42-4f85-843f-24ff69f4a643", vmIDResp.VMUniqueID)
}

// Testing GetVMUniqueID API handler with failure
func TestGetVMUniqueIDFailed(t *testing.T) {
	ctx := context.TODO()
	ctx = context.WithValue(ctx, fakes.SimulateError, Interface{})
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cns.GetVMUniqueID, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	assert.Equal(t, http.StatusInternalServerError, w.Code)

	var vmIDResp cns.GetVMUniqueIDResponse
	err = json.NewDecoder(w.Body).Decode(&vmIDResp)
	require.NoError(t, err)
	assert.Equal(t, types.UnexpectedError, vmIDResp.Response.ReturnCode)
}

// IGNORE TEST AS IT IS FAILING. TODO:- Fix it https://msazure.visualstudio.com/One/_workitems/edit/7720083
// // Tests CreateNetwork functionality.

/*
func TestCreateNetwork(t *testing.T) {
	fmt.Println("Test: CreateNetwork")

	var body bytes.Buffer
	setEnv(t)
	// info := &cns.CreateNetworkRequest{
	// 	NetworkName: "azurenet",
	// }

	// json.NewEncoder(&body).Encode(info)

	// req, err := http.NewRequest(http.MethodPost, cns.CreateNetworkPath, &body)
	// if err != nil {
	// 	t.Fatal(err)
	// }

	// w := httptest.NewRecorder()
	// mux.ServeHTTP(w, req)

	httpc := &http.Client{}
	url := defaultCnsURL + cns.CreateNetworkPath
	log.Printf("CreateNetworkRequest url %v", url)

	payload := &cns.CreateNetworkRequest{
		NetworkName: "azurenet",
	}

	err := json.NewEncoder(&body).Encode(payload)
	if err != nil {
		t.Errorf("encoding json failed with %v", err)
	}

	res, err := httpc.Post(url, contentTypeJSON, &body)
	if err != nil {
		t.Errorf("[Azure cnsclient] HTTP Post returned error %v", err.Error())
	}

	defer res.Body.Close()
	var resp cns.Response

	// err = decodeResponse(res, &resp)
	// if err != nil || resp.ReturnCode != 0 {
	// 	t.Errorf("CreateNetwork failed with response %+v", resp)
	// } else {
	// 	fmt.Printf("CreateNetwork Responded with %+v\n", resp)
	// }

	err = json.NewDecoder(res.Body).Decode(&resp)
	if err != nil {
		t.Errorf("[Azure cnsclient] Error received while parsing ReleaseIPAddress response resp:%v err:%v", res.Body, err.Error())
	}

	if resp.ReturnCode != 0 {
		t.Errorf("[Azure cnsclient] ReleaseIPAddress received error response :%v", resp.Message)
		// return fmt.Errorf(resp.Message)
	}
}

func TestDeleteNetwork(t *testing.T) {
	fmt.Println("Test: DeleteNetwork")

	var body bytes.Buffer
	setEnv(t)
	info := &cns.DeleteNetworkRequest{
		NetworkName: "azurenet",
	}

	json.NewEncoder(&body).Encode(info)

	req, err := http.NewRequest(http.MethodPost, cns.DeleteNetworkPath, &body)
	if err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	var resp cns.Response

	err = decodeResponse(w, &resp)
	if err != nil || resp.ReturnCode != 0 {
		t.Errorf("DeleteNetwork failed with response %+v", resp)
	} else {
		fmt.Printf("DeleteNetwork Responded with %+v\n", resp)
	}
}

func TestReserveIPAddress(t *testing.T) {
	fmt.Println("Test: ReserveIPAddress")

	reserveIPRequest := cns.ReserveIPAddressRequest{ReservationID: "ip01"}
	reserveIPRequestJSON := new(bytes.Buffer)
	json.NewEncoder(reserveIPRequestJSON).Encode(reserveIPRequest)
	envRequest := cns.SetEnvironmentRequest{Location: "Azure", NetworkType: "Underlay"}
	envRequestJSON := new(bytes.Buffer)
	json.NewEncoder(envRequestJSON).Encode(envRequest)

	req, err := http.NewRequest(http.MethodPost, cns.ReserveIPAddressPath, envRequestJSON)
	if err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	var reserveIPAddressResponse cns.ReserveIPAddressResponse

	err = decodeResponse(w, &reserveIPAddressResponse)
	if err != nil || reserveIPAddressResponse.Response.ReturnCode != 0 {
		t.Errorf("SetEnvironment failed with response %+v", reserveIPAddressResponse)
	} else {
		fmt.Printf("SetEnvironment Responded with %+v\n", reserveIPAddressResponse)
	}
}

func TestReleaseIPAddress(t *testing.T) {
	fmt.Println("Test: ReleaseIPAddress")

	releaseIPRequest := cns.ReleaseIPAddressRequest{ReservationID: "ip01"}
	releaseIPAddressRequestJSON := new(bytes.Buffer)
	json.NewEncoder(releaseIPAddressRequestJSON).Encode(releaseIPRequest)

	req, err := http.NewRequest(http.MethodPost, cns.ReleaseIPAddressPath, releaseIPAddressRequestJSON)
	if err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	var releaseIPAddressResponse cns.Response

	err = decodeResponse(w, &releaseIPAddressResponse)
	if err != nil || releaseIPAddressResponse.ReturnCode != 0 {
		t.Errorf("SetEnvironment failed with response %+v", releaseIPAddressResponse)
	} else {
		fmt.Printf("SetEnvironment Responded with %+v\n", releaseIPAddressResponse)
	}
}

func TestGetUnhealthyIPAddresses(t *testing.T) {
	fmt.Println("Test: GetGhostIPAddresses")

	req, err := http.NewRequest(http.MethodGet, cns.GetUnhealthyIPAddressesPath, nil)
	if err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	var getIPAddressesResponse cns.GetIPAddressesResponse

	err = decodeResponse(w, &getIPAddressesResponse)
	if err != nil || getIPAddressesResponse.Response.ReturnCode != 0 {
		t.Errorf("GetUnhealthyIPAddresses failed with response %+v", getIPAddressesResponse)
	} else {
		fmt.Printf("GetUnhealthyIPAddresses Responded with %+v\n", getIPAddressesResponse)
	}
}

func TestGetIPAddressUtilization(t *testing.T) {
	fmt.Println("Test: GetIPAddressUtilization")

	req, err := http.NewRequest(http.MethodGet, cns.GetIPAddressUtilizationPath, nil)
	if err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	var iPAddressesUtilizationResponse cns.IPAddressesUtilizationResponse

	err = decodeResponse(w, &iPAddressesUtilizationResponse)
	if err != nil || iPAddressesUtilizationResponse.Response.ReturnCode != 0 {
		t.Errorf("GetIPAddressUtilization failed with response %+v\n", iPAddressesUtilizationResponse)
	} else {
		fmt.Printf("GetIPAddressUtilization Responded with %+v\n", iPAddressesUtilizationResponse)
	}
}

func TestGetHostLocalIP(t *testing.T) {
	fmt.Println("Test: GetHostLocalIP")

	setEnv(t)

	req, err := http.NewRequest(http.MethodGet, cns.GetHostLocalIPPath, nil)
	if err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	var hostLocalIPAddressResponse cns.HostLocalIPAddressResponse

	err = decodeResponse(w, &hostLocalIPAddressResponse)
	if err != nil || hostLocalIPAddressResponse.Response.ReturnCode != 0 {
		t.Errorf("GetHostLocalIP failed with response %+v", hostLocalIPAddressResponse)
	} else {
		fmt.Printf("GetHostLocalIP Responded with %+v\n", hostLocalIPAddressResponse)
	}
}
*/

// TestGetAllNetworkContainersWithIPv6Configuration verifies that GetAllNetworkContainers API
// returns IPv6Configuration when present (ServiceFabric/Swiftv1 multitenancy scenario)
func TestGetAllNetworkContainersWithIPv6Configuration(t *testing.T) {
	setEnv(t)
	cleanupAllNetworkContainers()
	err := setOrchestratorType(t, cns.ServiceFabric)
	require.NoError(t, err)

	ipv6Config := cns.IPConfiguration{
		DNSServers:       []string{"2001:4860:4860::8888", "2001:4860:4860::8844"},
		GatewayIPAddress: "2001:db8::1",
		IPSubnet:         cns.IPSubnet{IPAddress: "2001:db8::5", PrefixLength: 64},
	}

	ncParamsWithIPv6 := []createOrUpdateNetworkContainerParams{
		{ncIP: "11.0.0.5", ncType: cns.AzureContainerInstance, ncID: "a47ac10b-58cc-0372-8567-0e02b2c3d479", ncVersion: "0", ipv6Config: ipv6Config},
	}

	err = createOrUpdateNetworkContainerWithParams(ncParamsWithIPv6[0])
	require.NoError(t, err)

	// Retrieve all NCs and verify IPv6Configuration is present
	ncResponses, err := getAllNetworkContainers(t, ncParamsWithIPv6)
	require.NoError(t, err)

	require.Len(t, ncResponses.NetworkContainers, 1, "Expected 1 network container")

	nc := ncResponses.NetworkContainers[0]

	// Verify IPv6 configuration is present and correct
	assert.Equal(t, ipv6Config.IPSubnet.IPAddress, nc.IPv6Configuration.IPSubnet.IPAddress, "IPv6 address mismatch")
	assert.Equal(t, ipv6Config.IPSubnet.PrefixLength, nc.IPv6Configuration.IPSubnet.PrefixLength, "IPv6 prefix length mismatch")
	assert.Equal(t, ipv6Config.GatewayIPAddress, nc.IPv6Configuration.GatewayIPAddress, "IPv6 gateway mismatch")
	assert.Len(t, nc.IPv6Configuration.DNSServers, len(ipv6Config.DNSServers), "IPv6 DNS servers count mismatch")

	// Cleanup
	err = deleteNetworkContainerWithParams(ncParamsWithIPv6[0])
	require.NoError(t, err)
}

// TestGetAllNetworkContainersBackwardCompatibilityEmptyIPv6 verifies backward compatibility
// when IPv6Configuration is not provided (empty) in ServiceFabric scenario
func TestGetAllNetworkContainersBackwardCompatibilityEmptyIPv6(t *testing.T) {
	setEnv(t)
	cleanupAllNetworkContainers()
	err := setOrchestratorType(t, cns.ServiceFabric)
	require.NoError(t, err)

	// Create NC without IPv6Configuration (backward compatibility test, ipv6Config left as zero value)
	ncParams := []createOrUpdateNetworkContainerParams{
		{ncIP: "11.0.0.5", ncType: cns.AzureContainerInstance, ncID: "a47ac10b-58cc-0372-8567-0e02b2c3d480", ncVersion: "0"},
	}

	err = createOrUpdateNetworkContainerWithParams(ncParams[0])
	require.NoError(t, err)

	// Retrieve all NCs and verify IPv6Configuration is empty but doesn't cause errors
	ncResponses, err := getAllNetworkContainers(t, ncParams)
	require.NoError(t, err)

	require.Len(t, ncResponses.NetworkContainers, 1, "Expected 1 network container")

	nc := ncResponses.NetworkContainers[0]

	// Verify IPv6Configuration is empty (zero value) and safe
	assert.Empty(t, nc.IPv6Configuration.IPSubnet.IPAddress, "Expected empty IPv6 address")
	assert.Zero(t, nc.IPv6Configuration.IPSubnet.PrefixLength, "Expected IPv6 prefix length 0")
	assert.Empty(t, nc.IPv6Configuration.GatewayIPAddress, "Expected empty IPv6 gateway")

	// Cleanup
	err = deleteNetworkContainerWithParams(ncParams[0])
	require.NoError(t, err)
}

// TestPostNetworkContainersWithIPv6 verifies POST endpoint correctly stores IPv6Configuration from DNC
// in ServiceFabric/Swiftv1 multitenancy scenario
func TestPostNetworkContainersWithIPv6(t *testing.T) {
	setEnv(t)
	cleanupAllNetworkContainers()
	err := setOrchestratorType(t, cns.ServiceFabric)
	require.NoError(t, err)

	ncParamsWithIPv6 := []createOrUpdateNetworkContainerParams{
		{
			ncIP: "11.0.0.5", ncType: cns.AzureContainerInstance, ncID: "a47ac10b-58cc-0372-8567-0e02b2c3d481", ncVersion: "0",
			ipv6Config: cns.IPConfiguration{
				DNSServers:       []string{"2001:4860:4860::8888"},
				GatewayIPAddress: "2001:db8::1",
				IPSubnet:         cns.IPSubnet{IPAddress: "2001:db8::5", PrefixLength: 64},
			},
		},
		{
			ncIP: "11.0.0.6", ncType: cns.AzureContainerInstance, ncID: "a47ac10b-58cc-0372-8567-0e02b2c3d482", ncVersion: "0",
			ipv6Config: cns.IPConfiguration{
				DNSServers:       []string{"2001:4860:4860::8888"},
				GatewayIPAddress: "2001:db8::1",
				IPSubnet:         cns.IPSubnet{IPAddress: "2001:db8::6", PrefixLength: 64},
			},
		},
	}

	err = postAllNetworkContainers(t, ncParamsWithIPv6)
	require.NoError(t, err)

	// Verify NCs were stored with IPv6Configuration
	ncResponses, err := getAllNetworkContainers(t, ncParamsWithIPv6)
	require.NoError(t, err)

	// Verify each NC has IPv6Configuration (index by NC ID to avoid ordering assumptions)
	ncByID := make(map[string]cns.GetNetworkContainerResponse, len(ncResponses.NetworkContainers))
	for _, nc := range ncResponses.NetworkContainers {
		ncByID[nc.NetworkContainerID] = nc
	}
	for i, params := range ncParamsWithIPv6 {
		ncID := "Swift_" + params.ncID
		nc, ok := ncByID[ncID]
		require.True(t, ok, "NC %d (%s) not found in response", i, ncID)
		assert.Equal(t, params.ipv6Config.IPSubnet.IPAddress, nc.IPv6Configuration.IPSubnet.IPAddress, "NC %d: IPv6 address mismatch", i)
		assert.Equal(t, params.ipv6Config.GatewayIPAddress, nc.IPv6Configuration.GatewayIPAddress, "NC %d: IPv6 gateway mismatch", i)
	}

	// Cleanup
	for i := 0; i < len(ncParamsWithIPv6); i++ {
		err = deleteNetworkContainerWithParams(ncParamsWithIPv6[i])
		require.NoError(t, err)
	}
}

// cleanupAllNetworkContainers removes all NCs from the shared service state
// so that tests relying on exact NC counts are not affected by stale state
// left behind by prior test failures.
func cleanupAllNetworkContainers() {
	svc.Lock()
	defer svc.Unlock()
	for k := range svc.state.ContainerStatus {
		delete(svc.state.ContainerStatus, k)
	}
	for k := range svc.state.ContainerIDByOrchestratorContext {
		delete(svc.state.ContainerIDByOrchestratorContext, k)
	}
}
