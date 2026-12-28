package network

import (
	"errors"
	"fmt"
	"net"
	"runtime"
	"testing"

	"github.com/Azure/azure-container-networking/cni"
	"github.com/Azure/azure-container-networking/cni/util"
	"github.com/Azure/azure-container-networking/cns"
	cnscli "github.com/Azure/azure-container-networking/cns/client"
	"github.com/Azure/azure-container-networking/iptables"
	"github.com/Azure/azure-container-networking/network"
	"github.com/Azure/azure-container-networking/network/policy"
	cniSkel "github.com/containernetworking/cni/pkg/skel"
	"github.com/stretchr/testify/require"
)

var testPodInfo cns.KubernetesPodInfo

func getTestIPConfigRequest() cns.IPConfigRequest {
	return cns.IPConfigRequest{
		PodInterfaceID:      "testcont-testifname",
		InfraContainerID:    "testcontainerid",
		OrchestratorContext: marshallPodInfo(testPodInfo),
	}
}

func getTestIPConfigsRequest() cns.IPConfigsRequest {
	return cns.IPConfigsRequest{
		PodInterfaceID:      "testcont-testifname",
		InfraContainerID:    "testcontainerid",
		OrchestratorContext: marshallPodInfo(testPodInfo),
	}
}

func getTestOverlayGateway() net.IP {
	if runtime.GOOS == "windows" {
		return net.ParseIP("10.240.0.1")
	}

	return net.ParseIP("169.254.1.1")
}

func TestCNSIPAMInvoker_Add_Overlay(t *testing.T) {
	require := require.New(t) //nolint further usage of require without passing t

	// set new CNS API is not supported
	unsupportedAPIs := make(map[cnsAPIName]struct{})
	unsupportedAPIs["RequestIPs"] = struct{}{}

	macAddress := "12:34:56:78:9a:bc"
	parsedMacAddress, _ := net.ParseMAC(macAddress)

	type fields struct {
		podName      string
		podNamespace string
		cnsClient    cnsclient
		ipamMode     util.IpamMode
	}
	type args struct {
		nwCfg            *cni.NetworkConfig
		args             *cniSkel.CmdArgs
		hostSubnetPrefix *net.IPNet
		options          map[string]interface{}
	}

	tests := []struct {
		name                        string
		fields                      fields
		args                        args
		wantDefaultResult           network.InterfaceInfo
		wantSecondaryInterfacesInfo network.InterfaceInfo
		wantErr                     bool
	}{
		{
			name: "Test happy CNI Overlay add in v4overlay ipamMode",
			fields: fields{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				ipamMode:     util.Overlay,
				cnsClient: &MockCNSClient{
					unsupportedAPIs: unsupportedAPIs,
					require:         require,
					requestIP: requestIPAddressHandler{
						ipconfigArgument: cns.IPConfigRequest{
							PodInterfaceID:      "testcont-testifname3",
							InfraContainerID:    "testcontainerid3",
							OrchestratorContext: marshallPodInfo(testPodInfo),
						},
						result: &cns.IPConfigResponse{
							PodIpInfo: cns.PodIpInfo{
								PodIPConfig: cns.IPSubnet{
									IPAddress:    "10.240.1.242",
									PrefixLength: 16,
								},
								NetworkContainerPrimaryIPConfig: cns.IPConfiguration{
									IPSubnet: cns.IPSubnet{
										IPAddress:    "10.240.1.0",
										PrefixLength: 16,
									},
									DNSServers:       nil,
									GatewayIPAddress: "",
								},
								HostPrimaryIPInfo: cns.HostIPInfo{
									Gateway:   "10.224.0.1",
									PrimaryIP: "10.224.0.5",
									Subnet:    "10.224.0.0/16",
								},
								NICType: cns.InfraNIC,
							},
							Response: cns.Response{
								ReturnCode: 0,
								Message:    "",
							},
						},
						err: nil,
					},
				},
			},
			args: args{
				nwCfg: &cni.NetworkConfig{},
				args: &cniSkel.CmdArgs{
					ContainerID: "testcontainerid3",
					Netns:       "testnetns3",
					IfName:      "testifname3",
				},
				hostSubnetPrefix: getCIDRNotationForAddress("10.224.0.0/16"),
				options:          map[string]interface{}{},
			},
			wantDefaultResult: network.InterfaceInfo{
				IPConfigs: []*network.IPConfig{
					{
						Address: *getCIDRNotationForAddress("10.240.1.242/16"),
						Gateway: getTestOverlayGateway(),
					},
				},
				Routes: []network.RouteInfo{
					{
						Dst: network.Ipv4DefaultRouteDstPrefix,
						Gw:  getTestOverlayGateway(),
					},
				},
				NICType:          cns.InfraNIC,
				HostSubnetPrefix: *parseCIDR("10.224.0.0/16"),
			},
			wantErr: false,
		},
		{
			name: "Test happy CNI Overlay add in dualstack overlay ipamMode",
			fields: fields{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				ipamMode:     util.Overlay,
				cnsClient: &MockCNSClient{
					require: require,
					requestIPs: requestIPsHandler{
						ipconfigArgument: getTestIPConfigsRequest(),
						result: &cns.IPConfigsResponse{
							PodIPInfo: []cns.PodIpInfo{
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    "10.0.1.10",
										PrefixLength: 24,
									},
									NetworkContainerPrimaryIPConfig: cns.IPConfiguration{
										IPSubnet: cns.IPSubnet{
											IPAddress:    "10.0.1.0",
											PrefixLength: 24,
										},
										DNSServers:       nil,
										GatewayIPAddress: "10.0.0.1",
									},
									HostPrimaryIPInfo: cns.HostIPInfo{
										Gateway:   "10.0.0.1",
										PrimaryIP: "10.0.0.1",
										Subnet:    "10.0.0.0/24",
									},
									NICType: cns.InfraNIC,
								},
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    "fd11:1234::1",
										PrefixLength: 24,
									},
									NetworkContainerPrimaryIPConfig: cns.IPConfiguration{
										IPSubnet: cns.IPSubnet{
											IPAddress:    "fd11:1234::",
											PrefixLength: 112,
										},
										IPSubnetV6:         cns.IPSubnet{},
										DNSServers:         nil,
										GatewayIPAddress:   "fe80::1234:5678:9abc",
										GatewayIPv6Address: "",
									},
									HostPrimaryIPInfo: cns.HostIPInfo{
										Gateway:   "fe80::1234:5678:9abc",
										PrimaryIP: "fe80::1234:5678:9abc",
										Subnet:    "fd11:1234::/112",
									},
									NICType: cns.InfraNIC,
								},
							},
							Response: cns.Response{
								ReturnCode: 0,
								Message:    "",
							},
						},
						err: nil,
					},
				},
			},
			args: args{
				nwCfg: &cni.NetworkConfig{},
				args: &cniSkel.CmdArgs{
					ContainerID: "testcontainerid",
					Netns:       "testnetns",
					IfName:      "testifname",
				},
				hostSubnetPrefix: getCIDRNotationForAddress("10.0.0.1/24"),
				options:          map[string]interface{}{},
			},
			wantDefaultResult: network.InterfaceInfo{
				IPConfigs: []*network.IPConfig{
					{
						Address: *getCIDRNotationForAddress("10.0.1.10/24"),
						Gateway: net.ParseIP("10.0.0.1"),
					},
					{
						Address: *getCIDRNotationForAddress("fd11:1234::1/112"),
						Gateway: net.ParseIP("fe80::1234:5678:9abc"),
					},
				},
				Routes: []network.RouteInfo{
					{
						Dst: network.Ipv4DefaultRouteDstPrefix,
						Gw:  net.ParseIP("10.0.0.1"),
					},
					{
						Dst: network.Ipv6DefaultRouteDstPrefix,
						Gw:  net.ParseIP("fe80::1234:5678:9abc"),
					},
				},
				NICType:          cns.InfraNIC,
				HostSubnetPrefix: *parseCIDR("fd11:1234::/112"),
			},
			wantErr: false,
		},
		{
			name: "Test happy CNI add with InfraNIC + DelegatedNIC interfaces",
			fields: fields{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				ipamMode:     util.Overlay,
				cnsClient: &MockCNSClient{
					require: require,
					requestIPs: requestIPsHandler{
						ipconfigArgument: cns.IPConfigsRequest{
							PodInterfaceID:      "testcont-testifname3",
							InfraContainerID:    "testcontainerid3",
							OrchestratorContext: marshallPodInfo(testPodInfo),
						},
						result: &cns.IPConfigsResponse{
							PodIPInfo: []cns.PodIpInfo{
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    "10.0.1.10",
										PrefixLength: 24,
									},
									NetworkContainerPrimaryIPConfig: cns.IPConfiguration{
										IPSubnet: cns.IPSubnet{
											IPAddress:    "10.0.1.0",
											PrefixLength: 24,
										},
										DNSServers:       nil,
										GatewayIPAddress: "10.0.0.1",
									},
									HostPrimaryIPInfo: cns.HostIPInfo{
										Gateway:   "10.0.0.1",
										PrimaryIP: "10.0.0.1",
										Subnet:    "10.0.0.0/24",
									},
									NICType:           cns.InfraNIC,
									SkipDefaultRoutes: true,
								},
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    "20.240.1.242",
										PrefixLength: 24,
									},
									NICType:    cns.NodeNetworkInterfaceFrontendNIC,
									MacAddress: macAddress,
								},
							},
							Response: cns.Response{
								ReturnCode: 0,
								Message:    "",
							},
						},
						err: nil,
					},
				},
			},
			args: args{
				nwCfg: &cni.NetworkConfig{},
				args: &cniSkel.CmdArgs{
					ContainerID: "testcontainerid3",
					Netns:       "testnetns3",
					IfName:      "testifname3",
				},
				hostSubnetPrefix: getCIDRNotationForAddress("10.0.0.1/24"),
				options:          map[string]interface{}{},
			},
			wantDefaultResult: network.InterfaceInfo{
				IPConfigs: []*network.IPConfig{
					{
						Address: *getCIDRNotationForAddress("10.0.1.10/24"),
						Gateway: net.ParseIP("10.0.0.1"),
					},
				},
				Routes: []network.RouteInfo{
					{
						Dst: network.Ipv4DefaultRouteDstPrefix,
						Gw:  net.ParseIP("10.0.0.1"),
					},
				},
				NICType:           cns.InfraNIC,
				SkipDefaultRoutes: true,
				HostSubnetPrefix:  *parseCIDR("10.0.0.0/24"),
			},
			wantSecondaryInterfacesInfo: network.InterfaceInfo{
				IPConfigs: []*network.IPConfig{
					{
						Address: *getCIDRNotationForAddress("20.240.1.242/24"),
					},
				},
				Routes:     []network.RouteInfo{},
				NICType:    cns.NodeNetworkInterfaceFrontendNIC,
				MacAddress: parsedMacAddress,
				// secondaries don't have a host subnet prefix
			},
			wantErr: false,
		},
		{
			name: "Test fail CNI add with invalid mac in delegated VM nic response",
			fields: fields{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				ipamMode:     util.Overlay,
				cnsClient: &MockCNSClient{
					require: require,
					requestIPs: requestIPsHandler{
						ipconfigArgument: cns.IPConfigsRequest{
							PodInterfaceID:      "testcont-testifname3",
							InfraContainerID:    "testcontainerid3",
							OrchestratorContext: marshallPodInfo(testPodInfo),
						},
						result: &cns.IPConfigsResponse{
							PodIPInfo: []cns.PodIpInfo{
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    "10.0.1.10",
										PrefixLength: 24,
									},
									NetworkContainerPrimaryIPConfig: cns.IPConfiguration{
										IPSubnet: cns.IPSubnet{
											IPAddress:    "10.0.1.0",
											PrefixLength: 24,
										},
										DNSServers:       nil,
										GatewayIPAddress: "10.0.0.1",
									},
									HostPrimaryIPInfo: cns.HostIPInfo{
										Gateway:   "10.0.0.1",
										PrimaryIP: "10.0.0.1",
										Subnet:    "10.0.0.0/24",
									},
									NICType:           cns.InfraNIC,
									SkipDefaultRoutes: true,
								},
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    "20.240.1.242",
										PrefixLength: 24,
									},
									NICType:    cns.NodeNetworkInterfaceFrontendNIC,
									MacAddress: "bad mac",
								},
							},
							Response: cns.Response{
								ReturnCode: 0,
								Message:    "",
							},
						},
						err: nil,
					},
				},
			},
			args: args{
				nwCfg: &cni.NetworkConfig{},
				args: &cniSkel.CmdArgs{
					ContainerID: "testcontainerid3",
					Netns:       "testnetns3",
					IfName:      "testifname3",
				},
				hostSubnetPrefix: getCIDRNotationForAddress("10.0.0.1/24"),
				options:          map[string]interface{}{},
			},
			wantErr: true,
		},
		{
			name: "Test fail CNI add with invalid ip config in delegated VM nic response",
			fields: fields{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				ipamMode:     util.Overlay,
				cnsClient: &MockCNSClient{
					require: require,
					requestIPs: requestIPsHandler{
						ipconfigArgument: cns.IPConfigsRequest{
							PodInterfaceID:      "testcont-testifname3",
							InfraContainerID:    "testcontainerid3",
							OrchestratorContext: marshallPodInfo(testPodInfo),
						},
						result: &cns.IPConfigsResponse{
							PodIPInfo: []cns.PodIpInfo{
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    "10.0.1.10",
										PrefixLength: 24,
									},
									NetworkContainerPrimaryIPConfig: cns.IPConfiguration{
										IPSubnet: cns.IPSubnet{
											IPAddress:    "10.0.1.0",
											PrefixLength: 24,
										},
										DNSServers:       nil,
										GatewayIPAddress: "10.0.0.1",
									},
									HostPrimaryIPInfo: cns.HostIPInfo{
										Gateway:   "10.0.0.1",
										PrimaryIP: "10.0.0.1",
										Subnet:    "10.0.0.0/24",
									},
									NICType:           cns.InfraNIC,
									SkipDefaultRoutes: true,
								},
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    "bad ip",
										PrefixLength: 24,
									},
									NICType:    cns.NodeNetworkInterfaceFrontendNIC,
									MacAddress: macAddress,
								},
							},
							Response: cns.Response{
								ReturnCode: 0,
								Message:    "",
							},
						},
						err: nil,
					},
				},
			},
			args: args{
				nwCfg: &cni.NetworkConfig{},
				args: &cniSkel.CmdArgs{
					ContainerID: "testcontainerid3",
					Netns:       "testnetns3",
					IfName:      "testifname3",
				},
				hostSubnetPrefix: getCIDRNotationForAddress("10.0.0.1/24"),
				options:          map[string]interface{}{},
			},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			invoker := &CNSIPAMInvoker{
				podName:      tt.fields.podName,
				podNamespace: tt.fields.podNamespace,
				cnsClient:    tt.fields.cnsClient,
			}
			if tt.fields.ipamMode != "" {
				invoker.ipamMode = tt.fields.ipamMode
			}
			ipamAddResult, err := invoker.Add(IPAMAddConfig{nwCfg: tt.args.nwCfg, args: tt.args.args, options: tt.args.options})
			if tt.wantErr {
				require.Error(err)
			} else {
				require.NoError(err)
			}

			for _, ifInfo := range ipamAddResult.interfaceInfo {
				if ifInfo.NICType == cns.NodeNetworkInterfaceFrontendNIC {
					fmt.Printf("want:%+v\nrest:%+v\n", tt.wantSecondaryInterfacesInfo, ifInfo)
					if len(tt.wantSecondaryInterfacesInfo.IPConfigs) > 0 {
						require.EqualValues(tt.wantSecondaryInterfacesInfo, ifInfo, "incorrect response for delegatedNIC")
					}
				}
				if ifInfo.NICType == cns.InfraNIC {
					require.Equalf(tt.wantDefaultResult, ifInfo, "incorrect default response")
				}
			}
		})
	}
}

func TestCNSIPAMInvoker_Add(t *testing.T) {
	require := require.New(t) //nolint further usage of require without passing t
	type fields struct {
		podName      string
		podNamespace string
		cnsClient    cnsclient
		ipamMode     util.IpamMode
	}
	type args struct {
		nwCfg            *cni.NetworkConfig
		args             *cniSkel.CmdArgs
		hostSubnetPrefix *net.IPNet
		options          map[string]interface{}
	}
	valueOut := []byte(`{
		"Type": "ACL",
		"Action": "Block",
		"Direction": "Out",
		"Priority": 10000
	}`)

	valueIn := []byte(`{
		"Type": "ACL",
		"Action": "Block",
		"Direction": "In",
		"Priority": 10000
	}`)

	expectedEndpointPolicies := []policy.Policy{
		{
			Type: policy.EndpointPolicy,
			Data: valueOut,
		},
		{
			Type: policy.EndpointPolicy,
			Data: valueIn,
		},
	}
	tests := []struct {
		name                     string
		fields                   fields
		args                     args
		wantDefaultDenyEndpoints bool
		wantDefaultResult        network.InterfaceInfo
		wantMultitenantResult    network.InterfaceInfo
		wantErr                  bool
	}{
		{
			name: "Test happy CNI add",
			fields: fields{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				cnsClient: &MockCNSClient{
					require: require,
					requestIPs: requestIPsHandler{
						ipconfigArgument: getTestIPConfigsRequest(),
						result: &cns.IPConfigsResponse{
							PodIPInfo: []cns.PodIpInfo{
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    "10.0.1.10",
										PrefixLength: 24,
									},
									NetworkContainerPrimaryIPConfig: cns.IPConfiguration{
										IPSubnet: cns.IPSubnet{
											IPAddress:    "10.0.1.0",
											PrefixLength: 24,
										},
										DNSServers:       nil,
										GatewayIPAddress: "10.0.0.1",
									},
									HostPrimaryIPInfo: cns.HostIPInfo{
										Gateway:   "10.0.0.1",
										PrimaryIP: "10.0.0.1",
										Subnet:    "10.0.0.0/24",
									},
									NICType:          cns.InfraNIC,
									EndpointPolicies: expectedEndpointPolicies,
								},
							},
							Response: cns.Response{
								ReturnCode: 0,
								Message:    "",
							},
						},
						err: nil,
					},
				},
			},
			args: args{
				nwCfg: &cni.NetworkConfig{},
				args: &cniSkel.CmdArgs{
					ContainerID: "testcontainerid",
					Netns:       "testnetns",
					IfName:      "testifname",
				},
				hostSubnetPrefix: getCIDRNotationForAddress("10.0.0.1/24"),
				options:          map[string]interface{}{},
			},
			wantDefaultResult: network.InterfaceInfo{
				IPConfigs: []*network.IPConfig{
					{
						Address: *getCIDRNotationForAddress("10.0.1.10/24"),
						Gateway: net.ParseIP("10.0.0.1"),
					},
				},
				EndpointPolicies: expectedEndpointPolicies,
				Routes: []network.RouteInfo{
					{
						Dst: network.Ipv4DefaultRouteDstPrefix,
						Gw:  net.ParseIP("10.0.0.1"),
					},
				},
				NICType:          cns.InfraNIC,
				HostSubnetPrefix: *parseCIDR("10.0.0.0/24"),
			},
			wantDefaultDenyEndpoints: true,
			wantErr:                  false,
		},
		{
			name: "Test CNI add with pod ip info empty nictype",
			fields: fields{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				cnsClient: &MockCNSClient{
					require: require,
					requestIPs: requestIPsHandler{
						ipconfigArgument: getTestIPConfigsRequest(),
						result: &cns.IPConfigsResponse{
							PodIPInfo: []cns.PodIpInfo{
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    "10.0.1.10",
										PrefixLength: 24,
									},
									NetworkContainerPrimaryIPConfig: cns.IPConfiguration{
										IPSubnet: cns.IPSubnet{
											IPAddress:    "10.0.1.0",
											PrefixLength: 24,
										},
										DNSServers:       nil,
										GatewayIPAddress: "10.0.0.1",
									},
									HostPrimaryIPInfo: cns.HostIPInfo{
										Gateway:   "10.0.0.1",
										PrimaryIP: "10.0.0.1",
										Subnet:    "10.0.0.0/24",
									},
								},
							},
							Response: cns.Response{
								ReturnCode: 0,
								Message:    "",
							},
						},
						err: nil,
					},
				},
			},
			args: args{
				nwCfg: &cni.NetworkConfig{},
				args: &cniSkel.CmdArgs{
					ContainerID: "testcontainerid",
					Netns:       "testnetns",
					IfName:      "testifname",
				},
				hostSubnetPrefix: getCIDRNotationForAddress("10.0.0.1/24"),
				options:          map[string]interface{}{},
			},
			wantDefaultResult: network.InterfaceInfo{
				IPConfigs: []*network.IPConfig{
					{
						Address: *getCIDRNotationForAddress("10.0.1.10/24"),
						Gateway: net.ParseIP("10.0.0.1"),
					},
				},
				Routes: []network.RouteInfo{
					{
						Dst: network.Ipv4DefaultRouteDstPrefix,
						Gw:  net.ParseIP("10.0.0.1"),
					},
				},
				NICType:          cns.InfraNIC,
				HostSubnetPrefix: *parseCIDR("10.0.0.0/24"),
			},
			wantDefaultDenyEndpoints: false,
			wantErr:                  false,
		},
		{
			name: "Test happy CNI add for both ipv4 and ipv6",
			fields: fields{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				cnsClient: &MockCNSClient{
					require: require,
					requestIPs: requestIPsHandler{
						ipconfigArgument: getTestIPConfigsRequest(),
						result: &cns.IPConfigsResponse{
							PodIPInfo: []cns.PodIpInfo{
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    "10.0.1.10",
										PrefixLength: 24,
									},
									NetworkContainerPrimaryIPConfig: cns.IPConfiguration{
										IPSubnet: cns.IPSubnet{
											IPAddress:    "10.0.1.0",
											PrefixLength: 24,
										},
										DNSServers:       nil,
										GatewayIPAddress: "10.0.0.1",
									},
									HostPrimaryIPInfo: cns.HostIPInfo{
										Gateway:   "10.0.0.1",
										PrimaryIP: "10.0.0.1",
										Subnet:    "10.0.0.0/24",
									},
									NICType:          cns.InfraNIC,
									EndpointPolicies: expectedEndpointPolicies,
								},
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    "fd11:1234::1",
										PrefixLength: 24,
									},
									NetworkContainerPrimaryIPConfig: cns.IPConfiguration{
										IPSubnet: cns.IPSubnet{
											IPAddress:    "fd11:1234::",
											PrefixLength: 112,
										},
										DNSServers:       nil,
										GatewayIPAddress: "fe80::1234:5678:9abc",
									},
									HostPrimaryIPInfo: cns.HostIPInfo{
										Gateway:   "fe80::1234:5678:9abc",
										PrimaryIP: "fe80::1234:5678:9abc",
										Subnet:    "fd11:1234::/112",
									},
									NICType:          cns.InfraNIC,
									EndpointPolicies: expectedEndpointPolicies,
								},
							},
							Response: cns.Response{
								ReturnCode: 0,
								Message:    "",
							},
						},
						err: nil,
					},
				},
			},
			args: args{
				nwCfg: &cni.NetworkConfig{},
				args: &cniSkel.CmdArgs{
					ContainerID: "testcontainerid",
					Netns:       "testnetns",
					IfName:      "testifname",
				},
				hostSubnetPrefix: getCIDRNotationForAddress("10.0.0.1/24"),
				options:          map[string]interface{}{},
			},
			wantDefaultResult: network.InterfaceInfo{
				IPConfigs: []*network.IPConfig{
					{
						Address: *getCIDRNotationForAddress("10.0.1.10/24"),
						Gateway: net.ParseIP("10.0.0.1"),
					},
					{
						Address: *getCIDRNotationForAddress("fd11:1234::1/112"),
						Gateway: net.ParseIP("fe80::1234:5678:9abc"),
					},
				},
				EndpointPolicies: expectedEndpointPolicies,
				Routes: []network.RouteInfo{
					{
						Dst: network.Ipv4DefaultRouteDstPrefix,
						Gw:  net.ParseIP("10.0.0.1"),
					},
					{
						Dst: network.Ipv6DefaultRouteDstPrefix,
						Gw:  net.ParseIP("fe80::1234:5678:9abc"),
					},
				},
				NICType:          cns.InfraNIC,
				HostSubnetPrefix: *parseCIDR("fd11:1234::/112"),
			},
			wantDefaultDenyEndpoints: true,
			wantErr:                  false,
		},
		{
			name: "fail to request IP addresses from cns",
			fields: fields{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				cnsClient: &MockCNSClient{
					require: require,
					requestIPs: requestIPsHandler{
						ipconfigArgument: getTestIPConfigsRequest(),
						result: &cns.IPConfigsResponse{
							PodIPInfo: []cns.PodIpInfo{
								{
									EndpointPolicies: expectedEndpointPolicies,
								},
							},
							Response: cns.Response{
								ReturnCode: 0,
								Message:    "",
							},
						},
						err: errors.New("failed error from CNS"), //nolint "error for ut"

					},
				},
			},
			wantDefaultDenyEndpoints: false,
			wantErr:                  true,
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			invoker := &CNSIPAMInvoker{
				podName:      tt.fields.podName,
				podNamespace: tt.fields.podNamespace,
				cnsClient:    tt.fields.cnsClient,
			}
			if tt.fields.ipamMode != "" {
				invoker.ipamMode = tt.fields.ipamMode
			}
			ipamAddResult, err := invoker.Add(IPAMAddConfig{nwCfg: tt.args.nwCfg, args: tt.args.args, options: tt.args.options})
			if tt.wantErr {
				require.Equalf([]policy.Policy(nil), ipamAddResult.interfaceInfo[string(cns.InfraNIC)].EndpointPolicies, "There was an error requesting IP addresses from cns")
				require.Error(err)
			} else {
				require.NoError(err)
			}

			for _, ifInfo := range ipamAddResult.interfaceInfo {
				require.NotEqual("", string(ifInfo.NICType), "nictype should be auto populated if empty")
				if ifInfo.NICType == cns.NodeNetworkInterfaceFrontendNIC {
					fmt.Printf("want:%+v\nrest:%+v\n", tt.wantMultitenantResult, ifInfo)
					if len(tt.wantMultitenantResult.IPConfigs) > 0 {
						require.Equalf(tt.wantMultitenantResult, ifInfo, "incorrect multitenant response")
					}
				}
				if ifInfo.NICType == cns.InfraNIC {
					require.Equalf(tt.wantDefaultResult, ifInfo, "incorrect default response")
					if tt.wantDefaultDenyEndpoints {
						require.Equalf(expectedEndpointPolicies, ifInfo.EndpointPolicies, "Correct default deny ACL")
					} else {
						require.Equalf([]policy.Policy(nil), ifInfo.EndpointPolicies, "Correct default deny ACL")
					}
				}
			}
		})
	}
}

func TestCNSIPAMInvoker_Add_podsubnetv6(t *testing.T) {
	type testCase struct {
		name           string
		podIP          string
		ipConfig       cns.IPConfiguration
		wantGateway    string
		wantPrefixSize int
		wantErr        bool
	}

	tests := []testCase{
		{
			name:  "Test happy CNI add podsubnet mode ipv6 gateway and ipSubnetV6",
			podIP: "fd11:1234::1",
			ipConfig: cns.IPConfiguration{
				IPSubnet: cns.IPSubnet{
					IPAddress:    "fd11:1234::",
					PrefixLength: 112,
				},
				IPSubnetV6: cns.IPSubnet{
					IPAddress:    "fd11:1234::",
					PrefixLength: 64,
				},
				GatewayIPAddress:   "fe80::1",
				GatewayIPv6Address: "fd11:1234::1",
			},
			wantGateway:    "fd11:1234::1",
			wantPrefixSize: 64,
		},
		{
			name:  "Test happy CNI add podsubnet mode ipv6 gateway and empty ipSubnetV6",
			podIP: "fd11:1234::1",
			ipConfig: cns.IPConfiguration{
				IPSubnet: cns.IPSubnet{
					IPAddress:    "fd11:1234::",
					PrefixLength: 112,
				},
				IPSubnetV6:         cns.IPSubnet{},
				GatewayIPAddress:   "fe80::1",
				GatewayIPv6Address: "fd11:1234::1",
			},
			wantGateway:    "fd11:1234::1",
			wantPrefixSize: 112,
		},
		{
			name:  "Test happy CNI add podsubnet mode empty ipv6 gateway and ipSubnetV6",
			podIP: "fd11:1234::1",
			ipConfig: cns.IPConfiguration{
				IPSubnet: cns.IPSubnet{
					IPAddress:    "fd11:1234::",
					PrefixLength: 112,
				},
				IPSubnetV6: cns.IPSubnet{
					IPAddress:    "",
					PrefixLength: 64,
				},
				GatewayIPAddress:   "fe80::1",
				GatewayIPv6Address: "",
			},
			wantGateway:    "fe80::1",
			wantPrefixSize: 64,
		},
		{
			name:  "Test CNI add podsubnet mode invalid ipv6 gateway and PrefixLength 0 uses IPSubnet",
			podIP: "fd11:1234::1",
			ipConfig: cns.IPConfiguration{
				IPSubnet: cns.IPSubnet{
					IPAddress:    "fd11:1234::",
					PrefixLength: 64,
				},
				IPSubnetV6: cns.IPSubnet{
					IPAddress:    "",
					PrefixLength: 0,
				},
				GatewayIPAddress:   "fe80::1",
				GatewayIPv6Address: "bad-addr",
			},
			wantGateway:    "fe80::1",
			wantPrefixSize: 64,
		},
		{
			name:  "Test CNI add podsubnet mode ipv4 pod ignores populated ipv6 fields",
			podIP: "10.0.1.10",
			ipConfig: cns.IPConfiguration{
				IPSubnet: cns.IPSubnet{
					IPAddress:    "10.0.1.0",
					PrefixLength: 16,
				},
				IPSubnetV6: cns.IPSubnet{
					IPAddress:    "fd11:1234::",
					PrefixLength: 64,
				},
				GatewayIPAddress:   "10.0.0.1",
				GatewayIPv6Address: "fd11:1234::1",
			},
			wantGateway:    "10.0.0.1",
			wantPrefixSize: 16,
		},
		{
			name:  "Test CNI add invalid podIP returns error",
			podIP: "not-a-valid-ip",
			ipConfig: cns.IPConfiguration{
				IPSubnet: cns.IPSubnet{
					IPAddress:    "10.0.1.0",
					PrefixLength: 16,
				},
				IPSubnetV6: cns.IPSubnet{
					IPAddress:    "fd11:1234::",
					PrefixLength: 64,
				},
				GatewayIPAddress:   "10.0.0.1",
				GatewayIPv6Address: "fd11:1234::1",
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := require.New(t)
			invoker := &CNSIPAMInvoker{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				cnsClient: &MockCNSClient{
					require: req,
					requestIPs: requestIPsHandler{
						ipconfigArgument: getTestIPConfigsRequest(),
						result: &cns.IPConfigsResponse{
							PodIPInfo: []cns.PodIpInfo{
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    tt.podIP,
										PrefixLength: 24,
									},
									NetworkContainerPrimaryIPConfig: tt.ipConfig,
									HostPrimaryIPInfo: cns.HostIPInfo{
										Gateway:   "10.0.0.1",
										PrimaryIP: "10.0.0.2",
										Subnet:    "10.0.0.0/24",
									},
									NICType: cns.InfraNIC,
								},
							},
							Response: cns.Response{ReturnCode: 0},
						},
					},
				},
			}

			ipamAddResult, err := invoker.Add(IPAMAddConfig{
				nwCfg: &cni.NetworkConfig{},
				args: &cniSkel.CmdArgs{
					ContainerID: "testcontainerid",
					Netns:       "testnetns",
					IfName:      "testifname",
				},
				options: map[string]interface{}{},
			})

			if tt.wantErr {
				req.Error(err)
				return
			}

			req.NoError(err)

			ifInfo, ok := ipamAddResult.interfaceInfo[string(cns.InfraNIC)]
			req.True(ok)
			req.Len(ifInfo.IPConfigs, 1)
			req.Len(ifInfo.Routes, 1)

			req.Equal(tt.wantGateway, ifInfo.IPConfigs[0].Gateway.String())
			prefixSize, _ := ifInfo.IPConfigs[0].Address.Mask.Size()
			req.Equal(tt.wantPrefixSize, prefixSize)
			req.Equal(tt.wantGateway, ifInfo.Routes[0].Gw.String())
		})
	}
}

func TestCNSIPAMInvoker_Add_UnsupportedAPI(t *testing.T) {
	require := require.New(t) //nolint further usage of require without passing t

	// set new CNS API is not supported
	unsupportedAPIs := make(map[cnsAPIName]struct{})
	unsupportedAPIs["RequestIPs"] = struct{}{}

	type fields struct {
		podName      string
		podNamespace string
		cnsClient    cnsclient
		ipamMode     util.IpamMode
	}
	type args struct {
		nwCfg            *cni.NetworkConfig
		args             *cniSkel.CmdArgs
		hostSubnetPrefix *net.IPNet
		options          map[string]interface{}
	}

	tests := []struct {
		name    string
		fields  fields
		args    args
		want    network.InterfaceInfo
		wantErr bool
	}{
		{
			name: "Test happy CNI add for IPv4 without RequestIPs supported",
			fields: fields{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				cnsClient: &MockCNSClient{
					unsupportedAPIs: unsupportedAPIs,
					require:         require,
					requestIP: requestIPAddressHandler{
						ipconfigArgument: getTestIPConfigRequest(),
						result: &cns.IPConfigResponse{
							PodIpInfo: cns.PodIpInfo{
								PodIPConfig: cns.IPSubnet{
									IPAddress:    "10.0.1.10",
									PrefixLength: 24,
								},
								NetworkContainerPrimaryIPConfig: cns.IPConfiguration{
									IPSubnet: cns.IPSubnet{
										IPAddress:    "10.0.1.0",
										PrefixLength: 24,
									},
									DNSServers:       nil,
									GatewayIPAddress: "10.0.0.1",
								},
								HostPrimaryIPInfo: cns.HostIPInfo{
									Gateway:   "10.0.0.1",
									PrimaryIP: "10.0.0.1",
									Subnet:    "10.0.0.0/24",
								},
								NICType: cns.InfraNIC,
							},
							Response: cns.Response{
								ReturnCode: 0,
								Message:    "",
							},
						},
						err: nil,
					},
				},
			},
			args: args{
				nwCfg: &cni.NetworkConfig{},
				args: &cniSkel.CmdArgs{
					ContainerID: "testcontainerid",
					Netns:       "testnetns",
					IfName:      "testifname",
				},
				hostSubnetPrefix: getCIDRNotationForAddress("10.0.0.1/24"),
				options:          map[string]interface{}{},
			},
			want: network.InterfaceInfo{
				IPConfigs: []*network.IPConfig{
					{
						Address: *getCIDRNotationForAddress("10.0.1.10/24"),
						Gateway: net.ParseIP("10.0.0.1"),
					},
				},
				Routes: []network.RouteInfo{
					{
						Dst: network.Ipv4DefaultRouteDstPrefix,
						Gw:  net.ParseIP("10.0.0.1"),
					},
				},
				NICType:          cns.InfraNIC,
				HostSubnetPrefix: *parseCIDR("10.0.0.0/24"),
			},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			invoker := &CNSIPAMInvoker{
				podName:      tt.fields.podName,
				podNamespace: tt.fields.podNamespace,
				cnsClient:    tt.fields.cnsClient,
			}
			if tt.fields.ipamMode != "" {
				invoker.ipamMode = tt.fields.ipamMode
			}
			ipamAddResult, err := invoker.Add(IPAMAddConfig{nwCfg: tt.args.nwCfg, args: tt.args.args, options: tt.args.options})
			if err != nil && tt.wantErr {
				t.Fatalf("expected an error %+v but none received", err)
			}
			require.NoError(err)

			for _, ifInfo := range ipamAddResult.interfaceInfo {
				if ifInfo.NICType == cns.InfraNIC {
					require.Equalf(tt.want, ifInfo, "incorrect ipv4 response")
				}
			}
		})
	}
}

func TestRequestIPAPIsFail(t *testing.T) {
	require := require.New(t) //nolint further usage of require without passing t

	type fields struct {
		podName      string
		podNamespace string
		cnsClient    cnsclient
		ipamMode     util.IpamMode
	}
	type args struct {
		nwCfg            *cni.NetworkConfig
		args             *cniSkel.CmdArgs
		hostSubnetPrefix *net.IPNet
		options          map[string]interface{}
	}

	tests := []struct {
		name    string
		fields  fields
		args    args
		wantErr bool
	}{
		{
			name: "Test happy CNI add for dualstack mode with both requestIP and requestIPs get failed",
			fields: fields{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				cnsClient: &MockCNSClient{
					require: require,
					requestIPs: requestIPsHandler{
						ipconfigArgument: getTestIPConfigsRequest(),
						result: &cns.IPConfigsResponse{
							PodIPInfo: []cns.PodIpInfo{
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    "10.0.1.10",
										PrefixLength: 24,
									},
									NetworkContainerPrimaryIPConfig: cns.IPConfiguration{
										IPSubnet: cns.IPSubnet{
											IPAddress:    "10.0.1.0",
											PrefixLength: 24,
										},
										DNSServers:       nil,
										GatewayIPAddress: "10.0.0.1",
									},
									HostPrimaryIPInfo: cns.HostIPInfo{
										Gateway:   "10.0.0.1",
										PrimaryIP: "10.0.0.1",
										Subnet:    "10.0.0.0/24",
									},
								},
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    "fd11:1234::1",
										PrefixLength: 112,
									},
									NetworkContainerPrimaryIPConfig: cns.IPConfiguration{
										IPSubnetV6: cns.IPSubnet{},
										IPSubnet: cns.IPSubnet{
											IPAddress:    "fd11:1234::",
											PrefixLength: 112,
										},
										DNSServers:       nil,
										GatewayIPAddress: "fe80::1234:5678:9abc",
									},
									HostPrimaryIPInfo: cns.HostIPInfo{
										Gateway:   "fe80::1234:5678:9abc",
										PrimaryIP: "fe80::1234:5678:9abc",
										Subnet:    "fd11:1234::/112",
									},
								},
							},
							Response: cns.Response{
								ReturnCode: 0,
								Message:    "",
							},
						},
						err: nil,
					},
				},
			},
			args: args{
				nwCfg: &cni.NetworkConfig{},
				args: &cniSkel.CmdArgs{
					ContainerID: "testcontainerid",
					Netns:       "testnetns1",
					IfName:      "testifname1",
				},
				hostSubnetPrefix: getCIDRNotationForAddress("10.0.0.1/24"),
				options:          map[string]interface{}{},
			},
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			invoker := &CNSIPAMInvoker{
				podName:      tt.fields.podName,
				podNamespace: tt.fields.podNamespace,
				cnsClient:    tt.fields.cnsClient,
			}
			if tt.fields.ipamMode != "" {
				invoker.ipamMode = tt.fields.ipamMode
			}
			_, err := invoker.Add(IPAMAddConfig{nwCfg: tt.args.nwCfg, args: tt.args.args, options: tt.args.options})
			if err == nil && tt.wantErr {
				t.Fatalf("expected an error %+v but none received", err)
			}
			if !errors.Is(err, errNoRequestIPFound) {
				t.Fatalf("expected an error %s but %v received", errNoRequestIPFound, err)
			}
		})
	}
}

func TestCNSIPAMInvoker_Delete(t *testing.T) {
	require := require.New(t) //nolint further usage of require without passing t
	type fields struct {
		podName      string
		podNamespace string
		cnsClient    cnsclient
	}
	type args struct {
		address *net.IPNet
		nwCfg   *cni.NetworkConfig
		args    *cniSkel.CmdArgs
		options map[string]interface{}
	}
	tests := []struct {
		name    string
		fields  fields
		args    args
		wantErr bool
	}{
		{
			name: "test delete happy path",
			fields: fields{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				cnsClient: &MockCNSClient{
					require: require,
					releaseIPs: releaseIPsHandler{
						ipconfigArgument: getTestIPConfigsRequest(),
					},
				},
			},
			args: args{
				nwCfg: nil,
				args: &cniSkel.CmdArgs{
					ContainerID: "testcontainerid",
					Netns:       "testnetns",
					IfName:      "testifname",
				},
				options: map[string]interface{}{},
			},
		},
		{
			name: "test delete not happy path",
			fields: fields{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				cnsClient: &MockCNSClient{
					releaseIPs: releaseIPsHandler{
						ipconfigArgument: getTestIPConfigsRequest(),
						err:              errors.New("handle CNS delete error"), //nolint ut error
					},
				},
			},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			invoker := &CNSIPAMInvoker{
				podName:      tt.fields.podName,
				podNamespace: tt.fields.podNamespace,
				cnsClient:    tt.fields.cnsClient,
			}
			err := invoker.Delete(tt.args.address, tt.args.nwCfg, tt.args.args, tt.args.options)
			if tt.wantErr {
				require.Error(err)
			} else {
				require.NoError(err)
			}
		})
	}
}

func TestCNSIPAMInvoker_Delete_Overlay(t *testing.T) {
	require := require.New(t) //nolint further usage of require without passing t

	// set new CNS API is not supported
	unsupportedAPIs := make(map[cnsAPIName]struct{})
	unsupportedAPIs["ReleaseIPs"] = struct{}{}

	type fields struct {
		podName      string
		podNamespace string
		cnsClient    cnsclient
		ipamMode     util.IpamMode
	}
	type args struct {
		address *net.IPNet
		nwCfg   *cni.NetworkConfig
		args    *cniSkel.CmdArgs
		options map[string]interface{}
	}
	tests := []struct {
		name    string
		fields  fields
		args    args
		wantErr bool
	}{
		{
			name: "test delete happy path in v4overlay ipamMode",
			fields: fields{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				ipamMode:     util.V4Overlay,
				cnsClient: &MockCNSClient{
					unsupportedAPIs: unsupportedAPIs,
					require:         require,
					releaseIP: releaseIPHandler{
						ipconfigArgument: getTestIPConfigRequest(),
					},
				},
			},
			args: args{
				nwCfg: nil,
				args: &cniSkel.CmdArgs{
					ContainerID: "testcontainerid",
					Netns:       "testnetns",
					IfName:      "testifname",
				},
				options: map[string]interface{}{},
			},
		},
		{
			name: "test delete happy path in dualStackOverlay ipamMode",
			fields: fields{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				ipamMode:     util.DualStackOverlay,
				cnsClient: &MockCNSClient{
					require: require,
					releaseIPs: releaseIPsHandler{
						ipconfigArgument: getTestIPConfigsRequest(),
					},
				},
			},
			args: args{
				nwCfg: nil,
				args: &cniSkel.CmdArgs{
					ContainerID: "testcontainerid",
					Netns:       "testnetns",
					IfName:      "testifname",
				},
				options: map[string]interface{}{},
			},
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			invoker := &CNSIPAMInvoker{
				podName:      tt.fields.podName,
				podNamespace: tt.fields.podNamespace,
				cnsClient:    tt.fields.cnsClient,
			}
			err := invoker.Delete(tt.args.address, tt.args.nwCfg, tt.args.args, tt.args.options)
			if tt.wantErr {
				require.Error(err)
			} else {
				require.NoError(err)
			}
		})
	}
}

func TestCNSIPAMInvoker_Delete_NotSupportedAPI(t *testing.T) {
	require := require.New(t) //nolint further usage of require without passing t
	// set new CNS API is not supported
	unsupportedAPIs := make(map[cnsAPIName]struct{})
	unsupportedAPIs["ReleaseIPs"] = struct{}{}

	type fields struct {
		podName      string
		podNamespace string
		cnsClient    cnsclient
	}
	type args struct {
		address *net.IPNet
		nwCfg   *cni.NetworkConfig
		args    *cniSkel.CmdArgs
		options map[string]interface{}
	}
	tests := []struct {
		name    string
		fields  fields
		args    args
		wantErr bool
	}{
		{
			name: "test delete happy path with unsupportedAPI",
			fields: fields{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				cnsClient: &MockCNSClient{
					unsupportedAPIs: unsupportedAPIs,
					require:         require,
					releaseIP: releaseIPHandler{
						ipconfigArgument: getTestIPConfigRequest(),
					},
				},
			},
			args: args{
				nwCfg: nil,
				args: &cniSkel.CmdArgs{
					ContainerID: "testcontainerid",
					Netns:       "testnetns",
					IfName:      "testifname",
				},
				options: map[string]interface{}{},
			},
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			invoker := &CNSIPAMInvoker{
				podName:      tt.fields.podName,
				podNamespace: tt.fields.podNamespace,
				cnsClient:    tt.fields.cnsClient,
			}
			err := invoker.Delete(tt.args.address, tt.args.nwCfg, tt.args.args, tt.args.options)
			if tt.wantErr {
				require.Error(err)
			} else {
				require.NoError(err)
			}
		})
	}
}

func TestCNSIPAMInvoker_Delete_DisableAsyncDelete(t *testing.T) {
	require := require.New(t) //nolint further usage of require without passing t

	connErr := cnscli.NewConnectionFailureErr(errConnectionRefused)

	tests := []struct {
		name          string
		disableAsync  bool
		releaseIPsErr error
		wantErr       bool
		wantConnErr   bool
	}{
		{
			name:          "connection failure with async delete disabled returns connection error",
			disableAsync:  true,
			releaseIPsErr: connErr,
			wantErr:       true,
			wantConnErr:   true,
		},
		{
			name:          "connection failure with async delete enabled attempts async write",
			disableAsync:  false,
			releaseIPsErr: connErr,
			wantErr:       true,
			wantConnErr:   false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(_ *testing.T) {
			invoker := &CNSIPAMInvoker{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				cnsClient: &MockCNSClient{
					require: require,
					releaseIPs: releaseIPsHandler{
						ipconfigArgument: getTestIPConfigsRequest(),
						err:              tt.releaseIPsErr,
					},
				},
			}
			nwCfg := &cni.NetworkConfig{
				DisableAsyncDelete: tt.disableAsync,
			}
			args := &cniSkel.CmdArgs{
				ContainerID: "testcontainerid",
				Netns:       "testnetns",
				IfName:      "testifname",
			}
			err := invoker.Delete(nil, nwCfg, args, nil)
			require.Error(err)
			var target *cnscli.ConnectionFailureErr
			if tt.wantConnErr {
				require.ErrorAs(err, &target)
			} else {
				require.NotErrorAs(err, &target)
			}
		})
	}
}

func TestCNSIPAMInvoker_Delete_DisableAsyncDelete_UnsupportedAPI(t *testing.T) {
	require := require.New(t) //nolint further usage of require without passing t

	connErr := cnscli.NewConnectionFailureErr(errConnectionRefused)
	unsupportedAPIs := make(map[cnsAPIName]struct{})
	unsupportedAPIs["ReleaseIPs"] = struct{}{}

	tests := []struct {
		name         string
		disableAsync bool
		releaseIPErr error
		wantErr      bool
		wantConnErr  bool
	}{
		{
			name:         "unsupported API path with connection failure and async delete disabled returns connection error",
			disableAsync: true,
			releaseIPErr: connErr,
			wantErr:      true,
			wantConnErr:  true,
		},
		{
			name:         "unsupported API path with connection failure and async delete enabled attempts async write",
			disableAsync: false,
			releaseIPErr: connErr,
			wantErr:      true,
			wantConnErr:  false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(_ *testing.T) {
			invoker := &CNSIPAMInvoker{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				cnsClient: &MockCNSClient{
					unsupportedAPIs: unsupportedAPIs,
					require:         require,
					releaseIP: releaseIPHandler{
						ipconfigArgument: getTestIPConfigRequest(),
						err:              tt.releaseIPErr,
					},
				},
			}
			nwCfg := &cni.NetworkConfig{
				DisableAsyncDelete: tt.disableAsync,
			}
			args := &cniSkel.CmdArgs{
				ContainerID: "testcontainerid",
				Netns:       "testnetns",
				IfName:      "testifname",
			}
			err := invoker.Delete(nil, nwCfg, args, nil)
			require.Error(err)
			var target *cnscli.ConnectionFailureErr
			if tt.wantConnErr {
				require.ErrorAs(err, &target)
			} else {
				require.NotErrorAs(err, &target)
			}
		})
	}
}

func TestReleaseIPAPIsFail(t *testing.T) {
	require := require.New(t) //nolint further usage of require without passing t
	type fields struct {
		podName      string
		podNamespace string
		cnsClient    cnsclient
	}
	type args struct {
		address *net.IPNet
		nwCfg   *cni.NetworkConfig
		args    *cniSkel.CmdArgs
		options map[string]interface{}
	}
	tests := []struct {
		name    string
		fields  fields
		args    args
		wantErr bool
	}{
		{
			name: "test delete with both cns releaseIPs and releaseIP get failed",
			fields: fields{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				cnsClient: &MockCNSClient{
					require: require,
					releaseIPs: releaseIPsHandler{
						ipconfigArgument: getTestIPConfigsRequest(),
					},
				},
			},
			args: args{
				nwCfg: nil,
				args: &cniSkel.CmdArgs{
					ContainerID: "testcontainerid",
					Netns:       "testnetns1",
					IfName:      "testifname1",
				},
				options: map[string]interface{}{},
			},
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			invoker := &CNSIPAMInvoker{
				podName:      tt.fields.podName,
				podNamespace: tt.fields.podNamespace,
				cnsClient:    tt.fields.cnsClient,
			}
			err := invoker.Delete(tt.args.address, tt.args.nwCfg, tt.args.args, tt.args.options)
			if !errors.Is(err, errNoReleaseIPFound) {
				t.Fatalf("expected an error %s but %v received", errNoReleaseIPFound, err)
			}
		})
	}
}

func Test_setHostOptions(t *testing.T) {
	require := require.New(t) //nolint further usage of require without passing t
	type args struct {
		hostSubnetPrefix *net.IPNet
		ncSubnetPrefix   *net.IPNet
		options          map[string]interface{}
		info             IPResultInfo
	}
	tests := []struct {
		name        string
		args        args
		wantOptions map[string]interface{}
		wantErr     bool
	}{
		{
			name: "test happy path",
			args: args{
				hostSubnetPrefix: getCIDRNotationForAddress("10.0.1.0/24"),
				ncSubnetPrefix:   getCIDRNotationForAddress("10.0.1.0/24"),
				options:          map[string]interface{}{},
				info: IPResultInfo{
					podIPAddress:       "10.0.1.10",
					ncSubnetPrefix:     24,
					ncPrimaryIP:        "10.0.1.20",
					ncGatewayIPAddress: "10.0.1.1",
					hostSubnet:         "10.0.0.0/24",
					hostPrimaryIP:      "10.0.0.3",
					hostGateway:        "10.0.0.1",
				},
			},
			wantOptions: map[string]interface{}{
				network.IPTablesKey: []iptables.IPTableEntry{
					{
						Version: "4",
						Params:  "-t nat -N SWIFT",
					},
					{
						Version: "4",
						Params:  "-t nat -A POSTROUTING  -j SWIFT",
					},
					{
						Version: "4",
						Params:  "-t nat -I SWIFT 1  -m addrtype ! --dst-type local -s 10.0.1.0/24 -d 168.63.129.16 -p udp --dport 53 -j SNAT --to 10.0.1.20",
					},
					{
						Version: "4",
						Params:  "-t nat -I SWIFT 1  -m addrtype ! --dst-type local -s 10.0.1.0/24 -d 168.63.129.16 -p tcp --dport 53 -j SNAT --to 10.0.1.20",
					},
					{
						Version: "4",
						Params:  "-t nat -I SWIFT 1  -m addrtype ! --dst-type local -s 10.0.1.0/24 -d 169.254.169.254 -p tcp --dport 80 -j SNAT --to 10.0.0.3",
					},
				},
				network.RoutesKey: []network.RouteInfo{
					{
						Dst: *getCIDRNotationForAddress("10.0.1.0/24"),
						Gw:  net.ParseIP("10.0.0.1"),
					},
				},
			},

			wantErr: false,
		},
		{
			name: "test error on bad host subnet",
			args: args{
				info: IPResultInfo{
					hostSubnet: "",
				},
			},
			wantErr: true,
		},
		{
			name: "test error on nil hostsubnetprefix",
			args: args{
				info: IPResultInfo{
					hostSubnet: "10.0.0.0/24",
				},
			},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			err := setHostOptions(tt.args.ncSubnetPrefix, tt.args.options, &tt.args.info)
			if tt.wantErr {
				require.Error(err)
				return
			}
			require.NoError(err)

			require.Exactly(tt.wantOptions, tt.args.options)
		})
	}
}

func TestSetHostOptionsInvalidPrimaryIP(t *testing.T) {
	tests := []struct {
		name    string
		address string
	}{
		{name: "empty"},
		{name: "invalid", address: "invalid"},
		{name: "leading whitespace", address: " 10.0.1.20"},
		{name: "trailing whitespace", address: "10.0.1.20 "},
		{name: "subnet prefix", address: "10.0.1.20/24"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			options := map[string]interface{}{}
			info := IPResultInfo{
				ncPrimaryIP:   tt.address,
				hostPrimaryIP: "10.0.0.3",
				hostGateway:   "10.0.0.1",
			}

			err := setHostOptions(getCIDRNotationForAddress("10.0.1.0/24"), options, &info)
			require.ErrorContains(t, err, "network container primary IP address")
			require.Empty(t, options)
		})
	}
}

func Test_getInterfaceInfoKey(t *testing.T) {
	require := require.New(t) //nolint further usage of require without passing t
	inv := &CNSIPAMInvoker{}
	dummyMAC := "12:34:56:78:9a:bc"
	require.Equal(string(cns.InfraNIC), inv.getInterfaceInfoKey(cns.InfraNIC, dummyMAC))
	require.Equal(dummyMAC, inv.getInterfaceInfoKey(cns.NodeNetworkInterfaceFrontendNIC, dummyMAC))
	require.Equal("", inv.getInterfaceInfoKey(cns.NodeNetworkInterfaceFrontendNIC, ""))
	require.Equal(dummyMAC, inv.getInterfaceInfoKey(cns.BackendNIC, dummyMAC))
	require.Equal("", inv.getInterfaceInfoKey(cns.BackendNIC, ""))
}

func TestCNSIPAMInvokerAddDefaultRouteProgramming(t *testing.T) {
	const (
		frontendGatewayIP = "20.0.0.1"
		frontendPrimaryIP = "20.0.0.2"
		podInterfaceID    = "testcont-testifname1"
		containerID       = "testcontainerid1"
	)

	infraNIC := func(skipDefaultRoutes bool) cns.PodIpInfo {
		return cns.PodIpInfo{
			PodIPConfig: cns.IPSubnet{
				IPAddress:    "10.0.1.10",
				PrefixLength: 24,
			},
			NetworkContainerPrimaryIPConfig: cns.IPConfiguration{
				IPSubnet: cns.IPSubnet{
					IPAddress:    "10.0.1.0",
					PrefixLength: 24,
				},
				GatewayIPAddress: "10.0.0.1",
			},
			HostPrimaryIPInfo: cns.HostIPInfo{
				Gateway:   "10.0.0.1",
				PrimaryIP: "10.0.0.2",
				Subnet:    "10.0.0.0/24",
			},
			NICType:           cns.InfraNIC,
			SkipDefaultRoutes: skipDefaultRoutes,
		}
	}
	frontendNIC := func() cns.PodIpInfo {
		return cns.PodIpInfo{
			PodIPConfig: cns.IPSubnet{
				IPAddress:    "20.0.1.10",
				PrefixLength: 24,
			},
			HostPrimaryIPInfo: cns.HostIPInfo{
				Gateway:   frontendGatewayIP,
				PrimaryIP: frontendPrimaryIP,
				Subnet:    "20.0.0.0/24",
			},
			NICType:    cns.NodeNetworkInterfaceFrontendNIC,
			MacAddress: "12:34:56:78:9a:bc",
		}
	}

	tests := []struct {
		name                        string
		skipDefaultRouteProgramming bool
		podIPInfo                   []cns.PodIpInfo
		wantErr                     error
	}{
		{
			name:      "legacy response requires one CNI-managed owner",
			podIPInfo: []cns.PodIpInfo{infraNIC(false)},
		},
		{
			name:      "legacy response rejects no CNI-managed owner",
			podIPInfo: []cns.PodIpInfo{infraNIC(true)},
			wantErr:   errInvalidDefaultRouting,
		},
		{
			name:                        "skip programming response requires no CNI-managed owner",
			skipDefaultRouteProgramming: true,
			podIPInfo:                   []cns.PodIpInfo{infraNIC(true)},
		},
		{
			name:                        "skip programming response rejects a CNI-managed owner",
			skipDefaultRouteProgramming: true,
			podIPInfo:                   []cns.PodIpInfo{infraNIC(false)},
			wantErr:                     errInvalidSkipDefaultRouteProgramming,
		},
		{
			name:      "legacy response rejects multiple CNI-managed owners",
			podIPInfo: []cns.PodIpInfo{infraNIC(false), frontendNIC()},
			wantErr:   errInvalidDefaultRouting,
		},
		{
			name:                        "skip programming response rejects multiple CNI-managed owners",
			skipDefaultRouteProgramming: true,
			podIPInfo:                   []cns.PodIpInfo{infraNIC(false), frontendNIC()},
			wantErr:                     errInvalidSkipDefaultRouteProgramming,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testRequire := require.New(t)
			request := cns.IPConfigsRequest{
				PodInterfaceID:      podInterfaceID,
				InfraContainerID:    containerID,
				OrchestratorContext: marshallPodInfo(testPodInfo),
			}
			invoker := &CNSIPAMInvoker{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				cnsClient: &MockCNSClient{
					require: testRequire,
					requestIPs: requestIPsHandler{
						ipconfigArgument: request,
						result: &cns.IPConfigsResponse{
							PodIPInfo: tt.podIPInfo,
							PodConfigurations: cns.PodConfigurations{
								SkipDefaultRouteProgramming: tt.skipDefaultRouteProgramming,
							},
						},
					},
				},
			}

			_, err := invoker.Add(IPAMAddConfig{
				nwCfg: &cni.NetworkConfig{},
				args: &cniSkel.CmdArgs{
					ContainerID: containerID,
					Netns:       "testnetns1",
					IfName:      "testifname1",
				},
				options: map[string]interface{}{},
			})

			if tt.wantErr == nil {
				testRequire.NoError(err)
				return
			}
			testRequire.ErrorIs(err, tt.wantErr)
		})
	}
}

func TestCNSIPAMInvoker_Add_SwiftV2(t *testing.T) {
	require := require.New(t) //nolint further usage of require without passing t

	macAddress := "12:34:56:78:9a:bc"
	parsedMacAddress, _ := net.ParseMAC(macAddress)

	ibMacAddress := "bc:9a:78:56:34:12"
	ibParsedMacAddress, _ := net.ParseMAC(ibMacAddress)

	pnpID := "PCI\\VEN_15B3&DEV_101C&SUBSYS_000715B3&REV_00\\5&8c5acce&0&0"

	type fields struct {
		podName      string
		podNamespace string
		cnsClient    cnsclient
	}

	type args struct {
		nwCfg            *cni.NetworkConfig
		args             *cniSkel.CmdArgs
		hostSubnetPrefix *net.IPNet
		options          map[string]interface{}
	}

	tests := []struct {
		name                        string
		fields                      fields
		args                        args
		wantDefaultResult           network.InterfaceInfo
		wantSecondaryInterfacesInfo map[string]network.InterfaceInfo
		wantErr                     bool
	}{
		{
			name: "Test happy CNI add delegatedVMNIC type",
			fields: fields{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				cnsClient: &MockCNSClient{
					require: require,
					requestIPs: requestIPsHandler{
						ipconfigArgument: cns.IPConfigsRequest{
							PodInterfaceID:      "testcont-testifname1",
							InfraContainerID:    "testcontainerid1",
							OrchestratorContext: marshallPodInfo(testPodInfo),
						},
						result: &cns.IPConfigsResponse{
							PodIPInfo: []cns.PodIpInfo{
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    "10.1.1.10",
										PrefixLength: 24,
									},
									HostPrimaryIPInfo: cns.HostIPInfo{
										Gateway:   "10.0.0.1",
										PrimaryIP: "10.0.0.2",
										Subnet:    "10.0.0.1/24",
									},
									NICType:    cns.NodeNetworkInterfaceFrontendNIC,
									MacAddress: macAddress,
								},
							},
							Response: cns.Response{
								ReturnCode: 0,
								Message:    "",
							},
						},
						err: nil,
					},
				},
			},
			args: args{
				nwCfg: &cni.NetworkConfig{},
				args: &cniSkel.CmdArgs{
					ContainerID: "testcontainerid1",
					Netns:       "testnetns1",
					IfName:      "testifname1",
				},
				hostSubnetPrefix: getCIDRNotationForAddress("10.0.0.1/24"),
				options:          map[string]interface{}{},
			},
			wantSecondaryInterfacesInfo: map[string]network.InterfaceInfo{
				macAddress: {
					IPConfigs: []*network.IPConfig{
						{
							Address: *getCIDRNotationForAddress("10.1.1.10/24"),
						},
					},
					Routes:     []network.RouteInfo{},
					NICType:    cns.NodeNetworkInterfaceFrontendNIC,
					MacAddress: parsedMacAddress,
				},
			},
			wantErr: false,
		},
		{
			name: "Test happy CNI add with DelegatedNIC + BackendNIC interfaces",
			fields: fields{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				cnsClient: &MockCNSClient{
					require: require,
					requestIPs: requestIPsHandler{
						ipconfigArgument: cns.IPConfigsRequest{
							PodInterfaceID:      "testcont-testifname1",
							InfraContainerID:    "testcontainerid1",
							OrchestratorContext: marshallPodInfo(testPodInfo),
						},
						result: &cns.IPConfigsResponse{
							PodIPInfo: []cns.PodIpInfo{
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    "10.1.1.10",
										PrefixLength: 24,
									},
									HostPrimaryIPInfo: cns.HostIPInfo{
										Gateway:   "10.0.0.1",
										PrimaryIP: "10.0.0.2",
										Subnet:    "10.0.0.1/24",
									},
									NICType:           cns.NodeNetworkInterfaceFrontendNIC,
									MacAddress:        macAddress,
									SkipDefaultRoutes: false,
								},
								{
									MacAddress: ibMacAddress,
									NICType:    cns.BackendNIC,
									PnPID:      pnpID,
								},
							},
							Response: cns.Response{
								ReturnCode: 0,
								Message:    "",
							},
						},
						err: nil,
					},
				},
			},
			args: args{
				nwCfg: &cni.NetworkConfig{},
				args: &cniSkel.CmdArgs{
					ContainerID: "testcontainerid1",
					Netns:       "testnetns1",
					IfName:      "testifname1",
				},
				hostSubnetPrefix: getCIDRNotationForAddress("10.0.0.1/24"),
				options:          map[string]interface{}{},
			},
			wantSecondaryInterfacesInfo: map[string]network.InterfaceInfo{
				macAddress: {
					IPConfigs: []*network.IPConfig{
						{
							Address: *getCIDRNotationForAddress("10.1.1.10/24"),
						},
					},
					Routes:     []network.RouteInfo{},
					NICType:    cns.NodeNetworkInterfaceFrontendNIC,
					MacAddress: parsedMacAddress,
				},
				ibMacAddress: {
					NICType:    cns.BackendNIC,
					MacAddress: ibParsedMacAddress,
					PnPID:      network.PnPID(pnpID),
				},
			},
			wantErr: false,
		},
		{
			name: "Test happy CNI add with InfraNIC + DelegatedNIC + BackendNIC interfaces",
			fields: fields{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				cnsClient: &MockCNSClient{
					require: require,
					requestIPs: requestIPsHandler{
						ipconfigArgument: cns.IPConfigsRequest{
							PodInterfaceID:      "testcont-testifname1",
							InfraContainerID:    "testcontainerid1",
							OrchestratorContext: marshallPodInfo(testPodInfo),
						},
						result: &cns.IPConfigsResponse{
							PodIPInfo: []cns.PodIpInfo{
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    "10.0.1.10",
										PrefixLength: 24,
									},
									NetworkContainerPrimaryIPConfig: cns.IPConfiguration{
										IPSubnet: cns.IPSubnet{
											IPAddress:    "10.0.1.0",
											PrefixLength: 24,
										},
										DNSServers:       nil,
										GatewayIPAddress: "10.0.0.1",
									},
									HostPrimaryIPInfo: cns.HostIPInfo{
										Gateway:   "10.0.0.1",
										PrimaryIP: "10.0.0.1",
										Subnet:    "10.0.0.0/24",
									},
									NICType:           cns.InfraNIC,
									SkipDefaultRoutes: true,
								},
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    "20.1.1.10",
										PrefixLength: 24,
									},
									HostPrimaryIPInfo: cns.HostIPInfo{
										Gateway:   "20.0.0.1",
										PrimaryIP: "20.0.0.2",
										Subnet:    "20.0.0.1/24",
									},
									NICType:           cns.NodeNetworkInterfaceFrontendNIC,
									MacAddress:        macAddress,
									SkipDefaultRoutes: false,
								},
								{
									MacAddress: ibMacAddress,
									NICType:    cns.BackendNIC,
									PnPID:      pnpID,
								},
							},
							Response: cns.Response{
								ReturnCode: 0,
								Message:    "",
							},
						},
						err: nil,
					},
				},
			},
			args: args{
				nwCfg: &cni.NetworkConfig{},
				args: &cniSkel.CmdArgs{
					ContainerID: "testcontainerid1",
					Netns:       "testnetns1",
					IfName:      "testifname1",
				},
				hostSubnetPrefix: getCIDRNotationForAddress("10.0.0.1/24"),
				options:          map[string]interface{}{},
			},
			wantDefaultResult: network.InterfaceInfo{
				IPConfigs: []*network.IPConfig{
					{
						Address: *getCIDRNotationForAddress("10.0.1.10/24"),
						Gateway: net.ParseIP("10.0.0.1"),
					},
				},
				Routes: []network.RouteInfo{
					{
						Dst: network.Ipv4DefaultRouteDstPrefix,
						Gw:  net.ParseIP("10.0.0.1"),
					},
				},
				NICType:           cns.InfraNIC,
				SkipDefaultRoutes: true,
				HostSubnetPrefix:  *parseCIDR("10.0.0.0/24"),
			},
			wantSecondaryInterfacesInfo: map[string]network.InterfaceInfo{
				macAddress: {
					IPConfigs: []*network.IPConfig{
						{
							Address: *getCIDRNotationForAddress("20.1.1.10/24"),
						},
					},
					Routes:     []network.RouteInfo{},
					NICType:    cns.NodeNetworkInterfaceFrontendNIC,
					MacAddress: parsedMacAddress,
				},
				ibMacAddress: {
					NICType:    cns.BackendNIC,
					MacAddress: ibParsedMacAddress,
					PnPID:      network.PnPID(pnpID),
				},
			},
			wantErr: false,
		},
		{
			name: "Test happy CNI add delegatedVMNIC dual-stack with IPv6",
			fields: fields{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				cnsClient: &MockCNSClient{
					require: require,
					requestIPs: requestIPsHandler{
						ipconfigArgument: cns.IPConfigsRequest{
							PodInterfaceID:      "testcont-testifname1",
							InfraContainerID:    "testcontainerid1",
							OrchestratorContext: marshallPodInfo(testPodInfo),
						},
						result: &cns.IPConfigsResponse{
							PodIPInfo: []cns.PodIpInfo{
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    "10.1.1.10",
										PrefixLength: 24,
									},
									HostPrimaryIPInfo: cns.HostIPInfo{
										Gateway:   "10.0.0.1",
										PrimaryIP: "10.0.0.2",
										Subnet:    "10.0.0.1/24",
									},
									NICType:    cns.NodeNetworkInterfaceFrontendNIC,
									MacAddress: macAddress,
									NetworkContainerIPv6Config: cns.IPConfiguration{
										IPSubnet: cns.IPSubnet{
											IPAddress:    "fd12:3456:789a::10",
											PrefixLength: 64,
										},
										GatewayIPAddress: "fe80::1234:5678:9abc",
									},
								},
							},
							Response: cns.Response{
								ReturnCode: 0,
								Message:    "",
							},
						},
						err: nil,
					},
				},
			},
			args: args{
				nwCfg: &cni.NetworkConfig{},
				args: &cniSkel.CmdArgs{
					ContainerID: "testcontainerid1",
					Netns:       "testnetns1",
					IfName:      "testifname1",
				},
				hostSubnetPrefix: getCIDRNotationForAddress("10.0.0.1/24"),
				options:          map[string]interface{}{},
			},
			wantSecondaryInterfacesInfo: map[string]network.InterfaceInfo{
				macAddress: {
					IPConfigs: []*network.IPConfig{
						{
							Address: *getCIDRNotationForAddress("10.1.1.10/24"),
						},
						{
							Address: net.IPNet{
								IP:   net.ParseIP("fd12:3456:789a::10"),
								Mask: net.CIDRMask(64, 128),
							},
							Gateway: net.ParseIP("fe80::1234:5678:9abc"),
						},
					},
					Routes:     []network.RouteInfo{},
					NICType:    cns.NodeNetworkInterfaceFrontendNIC,
					MacAddress: parsedMacAddress,
				},
			},
			wantErr: false,
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			invoker := &CNSIPAMInvoker{
				podName:      tt.fields.podName,
				podNamespace: tt.fields.podNamespace,
				cnsClient:    tt.fields.cnsClient,
			}
			ipamAddResult, err := invoker.Add(IPAMAddConfig{nwCfg: tt.args.nwCfg, args: tt.args.args, options: tt.args.options})
			if tt.wantErr {
				require.Error(err)
			} else {
				require.NoError(err)
			}

			for _, ifInfo := range ipamAddResult.interfaceInfo {
				if ifInfo.NICType == cns.InfraNIC {
					fmt.Printf("want:%+v\nrest:%+v\n", tt.wantDefaultResult, ifInfo)
					require.Equalf(tt.wantDefaultResult, ifInfo, "incorrect ipv4 response")
				}

				if ifInfo.NICType == cns.BackendNIC {
					fmt.Printf("want:%+v\nrest:%+v\n", tt.wantSecondaryInterfacesInfo, ipamAddResult.interfaceInfo[ibMacAddress])
					require.EqualValues(tt.wantSecondaryInterfacesInfo[ibMacAddress], ipamAddResult.interfaceInfo[ibMacAddress], "incorrect response for IB")
				}

				if ifInfo.NICType == cns.NodeNetworkInterfaceFrontendNIC {
					fmt.Printf("want:%+v\nrest:%+v\n", tt.wantSecondaryInterfacesInfo[macAddress], ipamAddResult.interfaceInfo[macAddress])
					require.EqualValues(tt.wantSecondaryInterfacesInfo[macAddress], ipamAddResult.interfaceInfo[macAddress], "incorrect response for Delegated")
				}
			}
		})
	}
}

func TestShallowCopyIpamAddConfigOptions(t *testing.T) {
	opts := IPAMAddConfig{
		// mock different types of map value
		options: map[string]interface{}{
			network.SNATIPKey:   "10",
			dockerNetworkOption: "20",
			"intType":           10,
			"floatType":         0.51,
			"byteType":          byte('A'),
		},
	}

	// shallow copy all ipamAddConfig options
	res := opts.shallowCopyIpamAddConfigOptions()
	require.Equal(t, opts.options, res)

	// modified copied res and make sure original opts is not changed
	newSNATIPKeyValue := "100"
	newDockerNetworkOptionValue := "200"

	res[network.SNATIPKey] = newSNATIPKeyValue
	res[dockerNetworkOption] = newDockerNetworkOptionValue

	expectedOpts := map[string]interface{}{
		network.SNATIPKey:   newSNATIPKeyValue,
		dockerNetworkOption: newDockerNetworkOptionValue,
		"intType":           10,
		"floatType":         0.51,
		"byteType":          byte('A'),
	}
	require.Equal(t, expectedOpts, res)

	// make sure original object is equal to expected opts after copied res is changed
	expectedOriginalOpts := map[string]interface{}{
		network.SNATIPKey:   "10",
		dockerNetworkOption: "20",
		"intType":           10,
		"floatType":         0.51,
		"byteType":          byte('A'),
	}
	require.Equal(t, expectedOriginalOpts, opts.options)

	// shallow copy empty opts and make sure it does not break anything
	emptyOpts := IPAMAddConfig{
		options: map[string]interface{}{},
	}
	emptyRes := emptyOpts.shallowCopyIpamAddConfigOptions()
	require.Equal(t, emptyOpts.options, emptyRes)

	// shallow copy null opts and make sure it does not break anything
	nullOpts := IPAMAddConfig{
		options: nil,
	}
	nullRes := nullOpts.shallowCopyIpamAddConfigOptions()
	require.Equal(t, map[string]interface{}{}, nullRes)
}

// Test addBackendNICToResult() and configureSecondaryAddResult() to update secondary interfaces to cni Result
func TestAddNICsToCNIResult(t *testing.T) {
	require := require.New(t) //nolint further usage of require without passing t

	macAddress := "bc:9a:78:56:34:12"
	newMacAddress := "bc:9a:78:56:34:45"
	newParsedMacAddress, _ := net.ParseMAC(newMacAddress)
	newNCGatewayIPAddress := "40.0.0.1"

	pnpID := "PCI\\VEN_15B3&DEV_101C&SUBSYS_000715B3&REV_00\\5&8c5acce&0&0"
	newPnpID := "PCI\\VEN_15B3&DEV_101C&SUBSYS_000715B3&REV_00\\5&8c5acce&0&1"

	newPodIPConfig := &cns.IPSubnet{
		IPAddress:    "30.1.1.10",
		PrefixLength: 24,
	}

	newIP, newIPNet, _ := newPodIPConfig.GetIPNet()

	type fields struct {
		podName      string
		podNamespace string
		cnsClient    cnsclient
	}

	type args struct {
		nwCfg            *cni.NetworkConfig
		args             *cniSkel.CmdArgs
		hostSubnetPrefix *net.IPNet
		options          map[string]interface{}
		info             IPResultInfo
		podIPConfig      *cns.IPSubnet
	}

	tests := []struct {
		name                        string
		fields                      fields
		args                        args
		wantSecondaryInterfacesInfo map[string]network.InterfaceInfo
	}{
		{
			name: "add new backendNIC to cni Result",
			fields: fields{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				cnsClient: &MockCNSClient{
					require: require,
					requestIPs: requestIPsHandler{
						ipconfigArgument: cns.IPConfigsRequest{
							PodInterfaceID:      "testcont-testifname1",
							InfraContainerID:    "testcontainerid1",
							OrchestratorContext: marshallPodInfo(testPodInfo),
						},
						result: &cns.IPConfigsResponse{
							PodIPInfo: []cns.PodIpInfo{
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    "10.0.1.10",
										PrefixLength: 24,
									},
									NetworkContainerPrimaryIPConfig: cns.IPConfiguration{
										IPSubnet: cns.IPSubnet{
											IPAddress:    "10.0.1.0",
											PrefixLength: 24,
										},
										DNSServers:       nil,
										GatewayIPAddress: "10.0.0.1",
									},
									HostPrimaryIPInfo: cns.HostIPInfo{
										Gateway:   "10.0.0.1",
										PrimaryIP: "10.0.0.1",
										Subnet:    "10.0.0.0/24",
									},
									NICType: cns.InfraNIC,
								},
								{
									MacAddress: macAddress,
									NICType:    cns.BackendNIC,
									PnPID:      pnpID,
								},
							},
							Response: cns.Response{
								ReturnCode: 0,
								Message:    "",
							},
						},
						err: nil,
					},
				},
			},
			args: args{
				nwCfg: &cni.NetworkConfig{},
				args: &cniSkel.CmdArgs{
					ContainerID: "testcontainerid1",
					Netns:       "testnetns1",
					IfName:      "testifname1",
				},
				hostSubnetPrefix: getCIDRNotationForAddress("10.0.0.1/24"),
				options:          map[string]interface{}{},
				// update new pnpID, macAddress
				info: IPResultInfo{
					pnpID:      newPnpID,
					macAddress: newMacAddress,
					nicType:    cns.BackendNIC,
				},
			},
			wantSecondaryInterfacesInfo: map[string]network.InterfaceInfo{
				macAddress: {
					MacAddress: newParsedMacAddress,
					PnPID:      network.PnPID(newPnpID),
					NICType:    cns.BackendNIC,
				},
			},
		},
		{
			name: "add new delegatedVMNIC to cni Result",
			fields: fields{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				cnsClient: &MockCNSClient{
					require: require,
					requestIPs: requestIPsHandler{
						ipconfigArgument: cns.IPConfigsRequest{
							PodInterfaceID:      "testcont-testifname1",
							InfraContainerID:    "testcontainerid1",
							OrchestratorContext: marshallPodInfo(testPodInfo),
						},
						result: &cns.IPConfigsResponse{
							PodIPInfo: []cns.PodIpInfo{
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    "10.0.1.10",
										PrefixLength: 24,
									},
									NetworkContainerPrimaryIPConfig: cns.IPConfiguration{
										IPSubnet: cns.IPSubnet{
											IPAddress:    "10.0.1.0",
											PrefixLength: 24,
										},
										DNSServers:       nil,
										GatewayIPAddress: "10.0.0.1",
									},
									HostPrimaryIPInfo: cns.HostIPInfo{
										Gateway:   "10.0.0.1",
										PrimaryIP: "10.0.0.1",
										Subnet:    "10.0.0.0/24",
									},
									NICType:           cns.InfraNIC,
									SkipDefaultRoutes: true,
								},
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    "20.1.1.10",
										PrefixLength: 24,
									},
									HostPrimaryIPInfo: cns.HostIPInfo{
										Gateway:   "20.0.0.1",
										PrimaryIP: "20.0.0.2",
										Subnet:    "20.0.0.1/24",
									},
									NICType:    cns.NodeNetworkInterfaceFrontendNIC,
									MacAddress: macAddress,
								},
							},
							Response: cns.Response{
								ReturnCode: 0,
								Message:    "",
							},
						},
						err: nil,
					},
				},
			},
			args: args{
				nwCfg: &cni.NetworkConfig{},
				args: &cniSkel.CmdArgs{
					ContainerID: "testcontainerid1",
					Netns:       "testnetns1",
					IfName:      "testifname1",
				},
				hostSubnetPrefix: getCIDRNotationForAddress("10.0.0.1/24"),
				options:          map[string]interface{}{},
				// update podIPConfig
				podIPConfig: newPodIPConfig,
				// update new mac address and ncGatewayIPAddress
				info: IPResultInfo{
					macAddress:         newMacAddress,
					nicType:            cns.NodeNetworkInterfaceFrontendNIC,
					ncGatewayIPAddress: newNCGatewayIPAddress,
				},
			},
			wantSecondaryInterfacesInfo: map[string]network.InterfaceInfo{
				macAddress: {
					MacAddress: newParsedMacAddress,
					NICType:    cns.NodeNetworkInterfaceFrontendNIC,
					IPConfigs: []*network.IPConfig{
						{
							Address: net.IPNet{
								IP:   newIP,
								Mask: newIPNet.Mask,
							},
							Gateway: net.ParseIP(newNCGatewayIPAddress),
						},
					},
					Routes: []network.RouteInfo{},
				},
			},
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			invoker := &CNSIPAMInvoker{
				podName:      tt.fields.podName,
				podNamespace: tt.fields.podNamespace,
				cnsClient:    tt.fields.cnsClient,
			}
			ipamAddResult, err := invoker.Add(IPAMAddConfig{nwCfg: tt.args.nwCfg, args: tt.args.args, options: tt.args.options})
			if err != nil {
				t.Fatalf("Failed to create ipamAddResult due to error: %v", err)
			}

			for _, ifInfo := range ipamAddResult.interfaceInfo {
				if ifInfo.NICType == cns.BackendNIC {
					// add new backendNIC info to cni Result
					err := addBackendNICToResult(&tt.args.info, &ipamAddResult, macAddress)
					if err != nil {
						t.Fatalf("Failed to add backend NIC to cni Result due to error %v", err)
					}
					fmt.Printf("want:%+v\nrest:%+v\n", tt.wantSecondaryInterfacesInfo, ipamAddResult.interfaceInfo[macAddress])
					require.EqualValues(tt.wantSecondaryInterfacesInfo[macAddress], ipamAddResult.interfaceInfo[macAddress], "incorrect response for IB")
				}
				if ifInfo.NICType == cns.NodeNetworkInterfaceFrontendNIC {
					// add new secondaryInterfaceNIC to cni Result
					err := configureSecondaryAddResult(&tt.args.info, &ipamAddResult, tt.args.podIPConfig, macAddress)
					if err != nil {
						t.Fatalf("Failed to add secondary interface NIC %s to cni Result due to error %v", ifInfo.NICType, err)
					}
					fmt.Printf("want:%+v\nrest:%+v\n", tt.wantSecondaryInterfacesInfo, ipamAddResult.interfaceInfo[macAddress])
					require.EqualValues(tt.wantSecondaryInterfacesInfo[macAddress], ipamAddResult.interfaceInfo[macAddress], "incorrect response for delegatedVMNIC")
				}
			}
		})
	}
}

func TestAddBackendNICToResultRejectsInvalidPnPID(t *testing.T) {
	for _, tt := range []struct{ name, id string }{
		{"missing", ""},
		{"invalid character", `PCI\VEN_15B3"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			info := IPResultInfo{nicType: cns.BackendNIC, macAddress: "bc:9a:78:56:34:12", pnpID: tt.id}
			result := IPAMAddResult{interfaceInfo: map[string]network.InterfaceInfo{}}
			err := addBackendNICToResult(&info, &result, info.macAddress)
			require.ErrorIs(t, err, network.ErrInvalidPnPID)
			require.Empty(t, result.interfaceInfo)
		})
	}
}

// Test to add multiple IB NICs to make sure CNI receives all correct IB info from CNS
func TestMultipleIBNICsToResult(t *testing.T) {
	require := require.New(t) //nolint further usage of require without passing t

	firstMacAddress := "bc:9a:78:56:34:12"
	firstParsedMacAddress, _ := net.ParseMAC(firstMacAddress)

	secondMacAddress := "bc:9a:78:56:34:13"
	secondParsedMacAddress, _ := net.ParseMAC(secondMacAddress)

	thirdMacAddress := "bc:9a:78:56:34:14"
	thirdParsedMacAddress, _ := net.ParseMAC(thirdMacAddress)

	macAddressList := []string{firstMacAddress, secondMacAddress, thirdMacAddress}

	firstPnpID := "PCI\\VEN_15B3&DEV_101C&SUBSYS_000715B3&REV_00\\5&8c5acce&0&0"
	firstNewPnpID := "PCI\\VEN_15B3&DEV_101C&SUBSYS_000715B3&REV_00\\5&8c5acce&0&1"
	secondPnpID := "PCI\\VEN_15B3&DEV_101C&SUBSYS_000715B3&REV_00\\6&8c5acce&0&1"
	secondNewPnpID := "PCI\\VEN_15B3&DEV_101C&SUBSYS_000715B3&REV_00\\6&8c5acce&0&2"
	thirdPnpID := "PCI\\VEN_15B3&DEV_101C&SUBSYS_000715B3&REV_00\\7&8c5acce&0&2"
	thirdNewPnpID := "PCI\\VEN_15B3&DEV_101C&SUBSYS_000715B3&REV_00\\7&8c5acce&0&3"

	type fields struct {
		podName      string
		podNamespace string
		cnsClient    cnsclient
	}

	type args struct {
		nwCfg            *cni.NetworkConfig
		args             *cniSkel.CmdArgs
		hostSubnetPrefix *net.IPNet
		options          map[string]interface{}
		info             []IPResultInfo
	}

	tests := []struct {
		name                        string
		fields                      fields
		args                        args
		wantSecondaryInterfacesInfo map[string]network.InterfaceInfo
	}{
		{
			name: "add three backendNIC to cni Result",
			fields: fields{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				cnsClient: &MockCNSClient{
					require: require,
					requestIPs: requestIPsHandler{
						ipconfigArgument: cns.IPConfigsRequest{
							PodInterfaceID:      "testcont-testifname1",
							InfraContainerID:    "testcontainerid1",
							OrchestratorContext: marshallPodInfo(testPodInfo),
						},
						result: &cns.IPConfigsResponse{
							PodIPInfo: []cns.PodIpInfo{
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    "10.0.1.10",
										PrefixLength: 24,
									},
									NetworkContainerPrimaryIPConfig: cns.IPConfiguration{
										IPSubnet: cns.IPSubnet{
											IPAddress:    "10.0.1.0",
											PrefixLength: 24,
										},
										DNSServers:       nil,
										GatewayIPAddress: "10.0.0.1",
									},
									HostPrimaryIPInfo: cns.HostIPInfo{
										Gateway:   "10.0.0.1",
										PrimaryIP: "10.0.0.1",
										Subnet:    "10.0.0.0/24",
									},
									NICType: cns.InfraNIC,
								},
								{
									MacAddress: firstMacAddress,
									NICType:    cns.BackendNIC,
									PnPID:      firstPnpID,
								},
								{
									MacAddress: secondMacAddress,
									NICType:    cns.BackendNIC,
									PnPID:      secondPnpID,
								},
								{
									MacAddress: thirdMacAddress,
									NICType:    cns.BackendNIC,
									PnPID:      thirdPnpID,
								},
							},
							Response: cns.Response{
								ReturnCode: 0,
								Message:    "",
							},
						},
						err: nil,
					},
				},
			},
			args: args{
				nwCfg: &cni.NetworkConfig{},
				args: &cniSkel.CmdArgs{
					ContainerID: "testcontainerid1",
					Netns:       "testnetns1",
					IfName:      "testifname1",
				},
				hostSubnetPrefix: getCIDRNotationForAddress("10.0.0.1/24"),
				options:          map[string]interface{}{},
				info: []IPResultInfo{
					{
						pnpID:      firstNewPnpID, // update pnp ID
						macAddress: firstMacAddress,
						nicType:    cns.BackendNIC,
					},
					{
						pnpID:      secondNewPnpID, // update pnp ID
						macAddress: secondMacAddress,
						nicType:    cns.BackendNIC,
					},
					{
						pnpID:      thirdNewPnpID, // update pnp ID
						macAddress: thirdMacAddress,
						nicType:    cns.BackendNIC,
					},
				},
			},
			wantSecondaryInterfacesInfo: map[string]network.InterfaceInfo{
				firstMacAddress: {
					MacAddress: firstParsedMacAddress,
					PnPID:      network.PnPID(firstNewPnpID),
					NICType:    cns.BackendNIC,
				},
				secondMacAddress: {
					MacAddress: secondParsedMacAddress,
					PnPID:      network.PnPID(secondNewPnpID),
					NICType:    cns.BackendNIC,
				},
				thirdMacAddress: {
					MacAddress: thirdParsedMacAddress,
					PnPID:      network.PnPID(thirdNewPnpID),
					NICType:    cns.BackendNIC,
				},
			},
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			invoker := &CNSIPAMInvoker{
				podName:      tt.fields.podName,
				podNamespace: tt.fields.podNamespace,
				cnsClient:    tt.fields.cnsClient,
			}
			ipamAddResult, err := invoker.Add(IPAMAddConfig{nwCfg: tt.args.nwCfg, args: tt.args.args, options: tt.args.options})
			if err != nil {
				t.Fatalf("Failed to create ipamAddResult due to error: %v", err)
			}

			// add three new backendNICs info to cni Result
			err = addBackendNICToResult(&tt.args.info[0], &ipamAddResult, firstMacAddress)
			if err != nil {
				t.Fatalf("Failed to add first backend NIC to cni Result due to error %v", err)
			}
			err = addBackendNICToResult(&tt.args.info[1], &ipamAddResult, secondMacAddress)
			if err != nil {
				t.Fatalf("Failed to add second backend NIC to cni Result due to error %v", err)
			}
			err = addBackendNICToResult(&tt.args.info[2], &ipamAddResult, thirdMacAddress)
			if err != nil {
				t.Fatalf("Failed to add third backend NIC to cni Result due to error %v", err)
			}

			for _, macAddress := range macAddressList {
				t.Logf("want:%+v\nrest:%+v\n", tt.wantSecondaryInterfacesInfo[macAddress], ipamAddResult.interfaceInfo[macAddress])
				require.EqualValues(tt.wantSecondaryInterfacesInfo[macAddress], ipamAddResult.interfaceInfo[macAddress], "incorrect response for IB")
			}
		})
	}
}

func TestCNSIPAMInvoker_Add_ApipaNIC(t *testing.T) {
	require := require.New(t)

	type fields struct {
		podName      string
		podNamespace string
		cnsClient    cnsclient
		ipamMode     util.IpamMode
	}
	type args struct {
		nwCfg   *cni.NetworkConfig
		args    *cniSkel.CmdArgs
		options map[string]interface{}
	}

	tests := []struct {
		name            string
		fields          fields
		args            args
		wantApipaResult network.InterfaceInfo
		wantErr         bool
		wantErrMsg      string
	}{
		{
			name: "Test CNI Add with InfraNIC + ApipaNIC",
			fields: fields{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				cnsClient: &MockCNSClient{
					require: require,
					requestIPs: requestIPsHandler{
						ipconfigArgument: cns.IPConfigsRequest{
							PodInterfaceID:      "testcont-testifname",
							InfraContainerID:    "testcontainerid",
							OrchestratorContext: marshallPodInfo(testPodInfo),
						},
						result: &cns.IPConfigsResponse{
							PodIPInfo: []cns.PodIpInfo{
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    "10.0.1.10",
										PrefixLength: 24,
									},
									NetworkContainerPrimaryIPConfig: cns.IPConfiguration{
										IPSubnet: cns.IPSubnet{
											IPAddress:    "10.0.1.0",
											PrefixLength: 24,
										},
										GatewayIPAddress: "10.0.1.1",
									},
									HostPrimaryIPInfo: cns.HostIPInfo{
										Gateway:   "10.0.0.1",
										PrimaryIP: "10.0.0.1",
										Subnet:    "10.0.0.0/24",
									},
									NICType: cns.InfraNIC,
								},
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    "169.254.128.10",
										PrefixLength: 17,
									},
									NetworkContainerPrimaryIPConfig: cns.IPConfiguration{
										GatewayIPAddress: "169.254.128.1",
									},
									NICType:                    cns.ApipaNIC,
									NetworkContainerID:         "test-nc-id",
									AllowHostToNCCommunication: true,
									AllowNCToHostCommunication: false,
								},
							},
							Response: cns.Response{
								ReturnCode: 0,
								Message:    "",
							},
						},
						err: nil,
					},
				},
			},
			args: args{
				nwCfg: &cni.NetworkConfig{},
				args: &cniSkel.CmdArgs{
					ContainerID: "testcontainerid",
					Netns:       "testnetns",
					IfName:      "testifname",
				},
				options: map[string]interface{}{},
			},
			wantApipaResult: network.InterfaceInfo{
				IPConfigs: []*network.IPConfig{
					{
						Address: net.IPNet{
							IP:   net.ParseIP("169.254.128.10"),
							Mask: net.CIDRMask(17, 32),
						},
						Gateway: net.ParseIP("169.254.128.1"),
					},
				},
				NICType:                    cns.ApipaNIC,
				SkipDefaultRoutes:          true,
				NetworkContainerID:         "test-nc-id",
				AllowHostToNCCommunication: true,
				AllowNCToHostCommunication: false,
			},
			wantErr: false,
		},
		{
			name: "Test CNI add with Frontend Nic + ApipaNIC",
			fields: fields{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				cnsClient: &MockCNSClient{
					require: require,
					requestIPs: requestIPsHandler{
						ipconfigArgument: cns.IPConfigsRequest{
							PodInterfaceID:      "testcont-testifname",
							InfraContainerID:    "testcontainerid",
							OrchestratorContext: marshallPodInfo(testPodInfo),
						},
						result: &cns.IPConfigsResponse{
							PodIPInfo: []cns.PodIpInfo{
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    "10.0.1.10",
										PrefixLength: 24,
									},
									NetworkContainerPrimaryIPConfig: cns.IPConfiguration{
										IPSubnet: cns.IPSubnet{
											IPAddress:    "10.0.1.0",
											PrefixLength: 24,
										},
										GatewayIPAddress: "10.0.1.1",
									},
									HostPrimaryIPInfo: cns.HostIPInfo{
										Gateway:   "10.0.0.1",
										PrimaryIP: "10.0.0.1",
										Subnet:    "10.0.0.0/24",
									},
									MacAddress: "bc:9a:78:56:34:12",
									NICType:    cns.NodeNetworkInterfaceFrontendNIC,
								},
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    "169.254.5.50",
										PrefixLength: 16,
									},
									NetworkContainerPrimaryIPConfig: cns.IPConfiguration{
										GatewayIPAddress: "169.254.5.1",
									},
									NICType:                    cns.ApipaNIC,
									NetworkContainerID:         "mixed-nc-id",
									AllowHostToNCCommunication: true,
									AllowNCToHostCommunication: false,
								},
							},
							Response: cns.Response{
								ReturnCode: 0,
								Message:    "",
							},
						},
						err: nil,
					},
				},
			},
			args: args{
				nwCfg: &cni.NetworkConfig{},
				args: &cniSkel.CmdArgs{
					ContainerID: "testcontainerid",
					Netns:       "testnetns",
					IfName:      "testifname",
				},
				options: map[string]interface{}{},
			},
			wantApipaResult: network.InterfaceInfo{
				IPConfigs: []*network.IPConfig{
					{
						Address: net.IPNet{
							IP:   net.ParseIP("169.254.5.50"),
							Mask: net.CIDRMask(16, 32),
						},
						Gateway: net.ParseIP("169.254.5.1"),
					},
				},
				NICType:                    cns.ApipaNIC,
				SkipDefaultRoutes:          true,
				NetworkContainerID:         "mixed-nc-id",
				AllowHostToNCCommunication: true,
				AllowNCToHostCommunication: false,
			},
			wantErr: false,
		},
		{
			name: "Test CNI add with ApipaNIC fails when GetIPNet fails",
			fields: fields{
				podName:      testPodInfo.PodName,
				podNamespace: testPodInfo.PodNamespace,
				cnsClient: &MockCNSClient{
					require: require,
					requestIPs: requestIPsHandler{
						ipconfigArgument: cns.IPConfigsRequest{
							PodInterfaceID:      "testcont-testifname",
							InfraContainerID:    "testcontainerid",
							OrchestratorContext: marshallPodInfo(testPodInfo),
						},
						result: &cns.IPConfigsResponse{
							PodIPInfo: []cns.PodIpInfo{
								{
									PodIPConfig: cns.IPSubnet{
										IPAddress:    "invalid-ip-address",
										PrefixLength: 16,
									},
									NetworkContainerPrimaryIPConfig: cns.IPConfiguration{
										GatewayIPAddress: "169.254.1.1",
									},
									NICType:                    cns.ApipaNIC,
									NetworkContainerID:         "failed-nc-id",
									AllowHostToNCCommunication: false,
									AllowNCToHostCommunication: false,
								},
							},
							Response: cns.Response{
								ReturnCode: 0,
								Message:    "",
							},
						},
						err: nil,
					},
				},
			},
			args: args{
				nwCfg: &cni.NetworkConfig{},
				args: &cniSkel.CmdArgs{
					ContainerID: "testcontainerid",
					Netns:       "testnetns",
					IfName:      "testifname",
				},
				options: map[string]interface{}{},
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(_ *testing.T) {
			invoker := &CNSIPAMInvoker{
				podName:      tt.fields.podName,
				podNamespace: tt.fields.podNamespace,
				cnsClient:    tt.fields.cnsClient,
			}
			if tt.fields.ipamMode != "" {
				invoker.ipamMode = tt.fields.ipamMode
			}

			ipamAddResult, err := invoker.Add(IPAMAddConfig{
				nwCfg:   tt.args.nwCfg,
				args:    tt.args.args,
				options: tt.args.options,
			})

			if tt.wantErr {
				require.Error(err)
				return
			}

			require.NoError(err)

			// Find the ApipaNIC interface in the result
			var apipaInterfaceFound bool
			var actualApipaResult network.InterfaceInfo

			for _, ifInfo := range ipamAddResult.interfaceInfo {
				if ifInfo.NICType == cns.ApipaNIC {
					apipaInterfaceFound = true
					actualApipaResult = ifInfo
					break
				}
			}

			require.True(apipaInterfaceFound, "ApipaNIC interface should be found in the result")

			// Verify the ApipaNIC interface info
			// Lines around 2586-2590 should be:
			require.Equal(string(tt.wantApipaResult.NICType), string(actualApipaResult.NICType), "NICType should match expected value")
			require.Equal(tt.wantApipaResult.SkipDefaultRoutes, actualApipaResult.SkipDefaultRoutes)
			require.Equal(tt.wantApipaResult.NetworkContainerID, actualApipaResult.NetworkContainerID)
			require.Equal(tt.wantApipaResult.AllowHostToNCCommunication, actualApipaResult.AllowHostToNCCommunication)
			require.Equal(tt.wantApipaResult.AllowNCToHostCommunication, actualApipaResult.AllowNCToHostCommunication)

			// Verify IP configs
			require.Len(actualApipaResult.IPConfigs, 1, "Should have exactly one IP config for ApipaNIC")
			actualIPConfig := actualApipaResult.IPConfigs[0]
			expectedIPConfig := tt.wantApipaResult.IPConfigs[0]

			require.True(actualIPConfig.Address.IP.Equal(expectedIPConfig.Address.IP),
				"IP addresses should match: expected %s, got %s",
				expectedIPConfig.Address.IP, actualIPConfig.Address.IP)
			require.Equal(expectedIPConfig.Address.Mask, actualIPConfig.Address.Mask,
				"IP masks should match")

			if expectedIPConfig.Gateway != nil {
				require.NotNil(actualIPConfig.Gateway, "Gateway should not be nil")
				require.True(actualIPConfig.Gateway.Equal(expectedIPConfig.Gateway),
					"Gateway IPs should match: expected %s, got %s",
					expectedIPConfig.Gateway, actualIPConfig.Gateway)
			} else {
				require.Nil(actualIPConfig.Gateway, "Gateway should be nil")
			}
		})
	}
}

// Test configureSecondaryAddResult IPv6 path: validates all IPv6 validation branches.
func TestConfigureSecondaryAddResult_IPv6(t *testing.T) {
	macAddress := "12:34:56:78:9a:bc"

	tests := []struct {
		name        string
		info        IPResultInfo
		wantErr     bool
		wantErrIs   error
		wantIPCount int // expected number of IPConfigs after the call
	}{
		{
			name: "happy path: valid IPv6 + gateway appended",
			info: IPResultInfo{
				podIPAddress:         "10.0.1.10",
				ncGatewayIPAddress:   "10.0.0.1",
				macAddress:           macAddress,
				nicType:              cns.NodeNetworkInterfaceFrontendNIC,
				ncIPv6:               "fd12:3456:789a::1",
				ncSubnetPrefixIPv6:   64,
				ncGatewayIPv6Address: "fe80::1234:5678:9abc",
			},
			wantErr:     false,
			wantIPCount: 2, // IPv4 + IPv6
		},
		{
			name: "no IPv6 config — only IPv4 returned",
			info: IPResultInfo{
				podIPAddress:       "10.0.1.10",
				ncGatewayIPAddress: "10.0.0.1",
				macAddress:         macAddress,
				nicType:            cns.NodeNetworkInterfaceFrontendNIC,
				ncIPv6:             "", // empty → skip IPv6
			},
			wantErr:     false,
			wantIPCount: 1, // IPv4 only
		},
		{
			name: "invalid IPv6 address — unparseable",
			info: IPResultInfo{
				podIPAddress:         "10.0.1.10",
				ncGatewayIPAddress:   "10.0.0.1",
				macAddress:           macAddress,
				nicType:              cns.NodeNetworkInterfaceFrontendNIC,
				ncIPv6:               "not-an-ip",
				ncSubnetPrefixIPv6:   64,
				ncGatewayIPv6Address: "fe80::1",
			},
			wantErr:   true,
			wantErrIs: errInvalidIPv6Address,
		},
		{
			name: "IPv4-in-IPv6 field rejected",
			info: IPResultInfo{
				podIPAddress:         "10.0.1.10",
				ncGatewayIPAddress:   "10.0.0.1",
				macAddress:           macAddress,
				nicType:              cns.NodeNetworkInterfaceFrontendNIC,
				ncIPv6:               "10.0.0.5", // IPv4 in IPv6 field
				ncSubnetPrefixIPv6:   64,
				ncGatewayIPv6Address: "fe80::1",
			},
			wantErr:   true,
			wantErrIs: errInvalidIPv6Address,
		},
		{
			name: "invalid IPv6 gateway — unparseable",
			info: IPResultInfo{
				podIPAddress:         "10.0.1.10",
				ncGatewayIPAddress:   "10.0.0.1",
				macAddress:           macAddress,
				nicType:              cns.NodeNetworkInterfaceFrontendNIC,
				ncIPv6:               "fd12:3456:789a::1",
				ncSubnetPrefixIPv6:   64,
				ncGatewayIPv6Address: "bad-gateway",
			},
			wantErr:   true,
			wantErrIs: errInvalidGatewayIPv6,
		},
		{
			name: "IPv4 gateway in IPv6 gateway field rejected",
			info: IPResultInfo{
				podIPAddress:         "10.0.1.10",
				ncGatewayIPAddress:   "10.0.0.1",
				macAddress:           macAddress,
				nicType:              cns.NodeNetworkInterfaceFrontendNIC,
				ncIPv6:               "fd12:3456:789a::1",
				ncSubnetPrefixIPv6:   64,
				ncGatewayIPv6Address: "10.0.0.1", // IPv4 in v6 gateway field
			},
			wantErr:   true,
			wantErrIs: errInvalidGatewayIPv6,
		},
		{
			name: "empty IPv6 gateway rejected",
			info: IPResultInfo{
				podIPAddress:         "10.0.1.10",
				ncGatewayIPAddress:   "10.0.0.1",
				macAddress:           macAddress,
				nicType:              cns.NodeNetworkInterfaceFrontendNIC,
				ncIPv6:               "fd12:3456:789a::1",
				ncSubnetPrefixIPv6:   64,
				ncGatewayIPv6Address: "", // empty gateway
			},
			wantErr:   true,
			wantErrIs: errInvalidGatewayIPv6,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			podIPConfig := &cns.IPSubnet{
				IPAddress:    "10.0.1.10",
				PrefixLength: 24,
			}

			addResult := &IPAMAddResult{
				interfaceInfo: make(map[string]network.InterfaceInfo),
			}

			err := configureSecondaryAddResult(&tt.info, addResult, podIPConfig, macAddress)

			if tt.wantErr {
				require.ErrorIs(t, err, tt.wantErrIs)
				return
			}

			require.NoError(t, err)
			ifInfo, ok := addResult.interfaceInfo[macAddress]
			require.True(t, ok, "expected interface info for key %s", macAddress)
			require.Len(t, ifInfo.IPConfigs, tt.wantIPCount)

			if tt.wantIPCount == 2 {
				// Verify IPv6 IPConfig is the second entry
				v6Config := ifInfo.IPConfigs[1]
				require.True(t, net.ParseIP(tt.info.ncIPv6).Equal(v6Config.Address.IP),
					"IPv6 address mismatch: expected %s, got %s", tt.info.ncIPv6, v6Config.Address.IP)
				expectedMask := net.CIDRMask(int(tt.info.ncSubnetPrefixIPv6), 128)
				require.Equal(t, expectedMask, v6Config.Address.Mask, "IPv6 subnet mask mismatch")
				require.True(t, net.ParseIP(tt.info.ncGatewayIPv6Address).Equal(v6Config.Gateway),
					"IPv6 gateway mismatch: expected %s, got %s", tt.info.ncGatewayIPv6Address, v6Config.Gateway)
			}
		})
	}
}
