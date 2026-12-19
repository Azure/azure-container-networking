package cns

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestUnmarshalPodInfo(t *testing.T) {
	marshalledKubernetesPodInfo, _ := json.Marshal(KubernetesPodInfo{PodName: "pod", PodNamespace: "namespace"})
	tests := []struct {
		name    string
		b       []byte
		want    *podInfo
		wantErr bool
	}{
		{
			name: "orchestrator context",
			b:    []byte(`{"PodName":"pod","PodNamespace":"namespace"}`),
			want: &podInfo{
				KubernetesPodInfo: KubernetesPodInfo{
					PodName:      "pod",
					PodNamespace: "namespace",
				},
				Version: GlobalPodInfoScheme,
			},
		},
		{
			name: "marshalled orchestrator context",
			b:    marshalledKubernetesPodInfo,
			want: &podInfo{
				KubernetesPodInfo: KubernetesPodInfo{
					PodName:      "pod",
					PodNamespace: "namespace",
				},
				Version: GlobalPodInfoScheme,
			},
		},
		{
			name:    "malformed",
			b:       []byte(`{{}`),
			want:    nil,
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := &podInfo{}
			err := json.Unmarshal(tt.b, got)
			if tt.wantErr {
				assert.Error(t, err)
				return
			} else {
				assert.NoError(t, err)
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestIPConfigsResponsePodConfigurationsJSON(t *testing.T) {
	for _, tt := range []struct {
		name          string
		response      IPConfigsResponse
		wantSkipField bool
	}{
		{
			name:     "empty when false",
			response: IPConfigsResponse{},
		},
		{
			name: "included when true",
			response: IPConfigsResponse{
				PodConfigurations: PodConfigurations{
					SkipDefaultRouteProgramming: true,
				},
			},
			wantSkipField: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data, err := json.Marshal(tt.response) //nolint:musttag // response embeds pre-existing contract types
			assert.NoError(t, err)

			var decoded map[string]any
			assert.NoError(t, json.Unmarshal(data, &decoded))
			value, exists := decoded["podConfigurations"]
			assert.True(t, exists)
			configurations := value.(map[string]any)
			skipValue, skipExists := configurations["skipDefaultRouteProgramming"]
			assert.Equal(t, tt.wantSkipField, skipExists)
			if tt.wantSkipField {
				assert.Equal(t, true, skipValue)
			}
		})
	}
}

func TestNewPodInfoFromIPConfigsRequest(t *testing.T) {
	GlobalPodInfoScheme = InterfaceIDPodInfoScheme
	tests := []struct {
		name    string
		req     IPConfigsRequest
		want    PodInfo
		wantErr bool
	}{
		{
			name: "full req",
			req: IPConfigsRequest{
				PodInterfaceID:      "abcdef-eth0",
				InfraContainerID:    "abcdef",
				OrchestratorContext: []byte(`{"PodName":"pod","PodNamespace":"namespace"}`),
			},
			want: &podInfo{
				KubernetesPodInfo: KubernetesPodInfo{
					PodName:      "pod",
					PodNamespace: "namespace",
				},
				PodInterfaceID:      "abcdef-eth0",
				PodInfraContainerID: "abcdef",
				Version:             InterfaceIDPodInfoScheme,
			},
		},
		{
			name: "empty interface id",
			req: IPConfigsRequest{
				InfraContainerID:    "abcdef",
				OrchestratorContext: []byte(`{"PodName":"pod","PodNamespace":"namespace"}`),
			},
			want:    &podInfo{},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NewPodInfoFromIPConfigsRequest(tt.req)
			if tt.wantErr {
				assert.Error(t, err)
				return
			} else {
				assert.NoError(t, err)
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestCreateNetworkContainerRequestValidate(t *testing.T) {
	tests := []struct {
		name    string
		req     CreateNetworkContainerRequest
		wantErr bool
	}{
		{
			name: "valid",
			req: CreateNetworkContainerRequest{
				NetworkContainerid: "f47ac10b-58cc-0372-8567-0e02b2c3d479",
			},
			wantErr: false,
		},
		{
			name: "valid",
			req: CreateNetworkContainerRequest{
				NetworkContainerid: "f47ac10b-58cc-0372-8567-0e02b2c3d479",
				IPConfiguration: IPConfiguration{
					IPSubnet: IPSubnet{IPAddress: "10.0.0.4"},
				},
			},
			wantErr: false,
		},
		{
			name: "valid",
			req: CreateNetworkContainerRequest{
				NetworkContainerid: "f47ac10b-58cc-0372-8567-0e02b2c3d479",
				IPConfiguration: IPConfiguration{
					IPSubnet: IPSubnet{IPAddress: "2001:db8::4"},
				},
			},
			wantErr: false,
		},
		{
			name: "valid",
			req: CreateNetworkContainerRequest{
				NetworkContainerid: SwiftPrefix + "f47ac10b-58cc-0372-8567-0e02b2c3d479",
			},
			wantErr: false,
		},
		{
			name: "invalid",
			req: CreateNetworkContainerRequest{
				NetworkContainerid: "-f47ac10b-58cc-0372-8567-0e02b2c3d479",
			},
			wantErr: true,
		},
		{
			name: "invalid",
			req: CreateNetworkContainerRequest{
				NetworkContainerid: "f47ac10b-58cc-0372-8567-0e02b2c3d479",
				IPConfiguration: IPConfiguration{
					IPSubnet: IPSubnet{IPAddress: "10.0.0"},
				},
			},
			wantErr: true,
		},
		{
			name: "invalid",
			req: CreateNetworkContainerRequest{
				NetworkContainerid: "f47ac10b-58cc-0372-8567-0e02b2c3d479",
				IPConfiguration: IPConfiguration{
					IPSubnet: IPSubnet{IPAddress: "2001:db8:"},
				},
			},
			wantErr: true,
		},
		{
			name: "valid local ip configuration gateway",
			req: CreateNetworkContainerRequest{
				NetworkContainerid: "f47ac10b-58cc-0372-8567-0e02b2c3d479",
				LocalIPConfiguration: IPConfiguration{
					GatewayIPAddress: "169.254.0.1",
				},
			},
			wantErr: false,
		},
		{
			name: "invalid local ip configuration gateway",
			req: CreateNetworkContainerRequest{
				NetworkContainerid: "f47ac10b-58cc-0372-8567-0e02b2c3d479",
				LocalIPConfiguration: IPConfiguration{
					GatewayIPAddress: "169.254.0.1 & calc.exe",
				},
			},
			wantErr: true,
		},
		{
			name: "invalid local ip configuration primary ip address",
			req: CreateNetworkContainerRequest{
				NetworkContainerid: "f47ac10b-58cc-0372-8567-0e02b2c3d479",
				LocalIPConfiguration: IPConfiguration{
					IPSubnet: IPSubnet{IPAddress: "10.0.0"},
				},
			},
			wantErr: true,
		},
		{
			name: "invalid local ip configuration gateway with cidr prefix",
			req: CreateNetworkContainerRequest{
				NetworkContainerid: "f47ac10b-58cc-0372-8567-0e02b2c3d479",
				LocalIPConfiguration: IPConfiguration{
					GatewayIPAddress: "169.254.128.7/17",
				},
			},
			wantErr: true,
		},
		{
			name: "invalid local ip configuration primary ip address with cidr prefix",
			req: CreateNetworkContainerRequest{
				NetworkContainerid: "f47ac10b-58cc-0372-8567-0e02b2c3d479",
				LocalIPConfiguration: IPConfiguration{
					IPSubnet: IPSubnet{IPAddress: "169.254.128.7/17"},
				},
			},
			wantErr: true,
		},
		{
			name: "invalid local ip configuration gateway with ipv6 zone command injection",
			req: CreateNetworkContainerRequest{
				NetworkContainerid: "f47ac10b-58cc-0372-8567-0e02b2c3d479",
				LocalIPConfiguration: IPConfiguration{
					GatewayIPAddress: "fe80::1%1&calc.exe&rem",
				},
			},
			wantErr: true,
		},
		{
			name: "invalid local ip configuration primary ip address with ipv6 zone command injection",
			req: CreateNetworkContainerRequest{
				NetworkContainerid: "f47ac10b-58cc-0372-8567-0e02b2c3d479",
				LocalIPConfiguration: IPConfiguration{
					IPSubnet: IPSubnet{IPAddress: "fe80::1%1&calc.exe&rem"},
				},
			},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.req.Validate(); (err != nil) != tt.wantErr {
				t.Errorf("CreateNetworkContainerRequest.Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestPostNetworkContainersRequest_Validate(t *testing.T) {
	tests := []struct {
		name    string
		req     PostNetworkContainersRequest
		wantErr bool
	}{
		{
			name: "valid",
			req: PostNetworkContainersRequest{
				CreateNetworkContainerRequests: []CreateNetworkContainerRequest{
					{
						NetworkContainerid: "f47ac10b-58cc-0372-8567-0e02b2c3d479",
					},
					{
						NetworkContainerid:         "f47ac10b-58cc-0372-8567-0e02b2c3d478",
						PrimaryInterfaceIdentifier: "10.240.0.4",
						IPConfiguration: IPConfiguration{
							GatewayIPAddress: "10.0.0.1",
						},
					},
					{
						NetworkContainerid:         "a47ac10b-58cc-0372-8567-0e02b2c3d478",
						PrimaryInterfaceIdentifier: "10.240.0.4/24",
					},
				},
			},
			wantErr: false,
		},
		{
			name: "valid",
			req: PostNetworkContainersRequest{
				CreateNetworkContainerRequests: []CreateNetworkContainerRequest{
					{
						NetworkContainerid: "f47ac10b-58cc-0372-8567-0e02b2c3d479",
					},
					{
						NetworkContainerid: SwiftPrefix + "f47ac10b-58cc-0372-8567-0e02b2c3d478",
					},
				},
			},
			wantErr: false,
		},
		{
			name: "invalid",
			req: PostNetworkContainersRequest{
				CreateNetworkContainerRequests: []CreateNetworkContainerRequest{
					{
						NetworkContainerid: "f47ac10b-58cc-0372-8567-0e02b2c3d479",
					},
					{
						NetworkContainerid: "-f47ac10b-58cc-0372-8567-0e02b2c3d478",
					},
				},
			},
			wantErr: true,
		},
		{
			name: "invalid",
			req: PostNetworkContainersRequest{
				CreateNetworkContainerRequests: []CreateNetworkContainerRequest{
					{
						NetworkContainerid:         "f47ac10b-58cc-0372-8567-0e02b2c3d478",
						PrimaryInterfaceIdentifier: "10.240.0.4",
						IPConfiguration: IPConfiguration{
							GatewayIPAddress: "10.0.0.1;",
						},
					},
				},
			},
			wantErr: true,
		},
		{
			name: "invalid",
			req: PostNetworkContainersRequest{
				CreateNetworkContainerRequests: []CreateNetworkContainerRequest{
					{
						NetworkContainerid:         "f47ac10b-58cc-0372-8567-0e02b2c3d478",
						PrimaryInterfaceIdentifier: "-10.240.0.4",
						IPConfiguration: IPConfiguration{
							GatewayIPAddress: "10.0.0.1",
						},
					},
				},
			},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.req.Validate(); (err != nil) != tt.wantErr {
				t.Errorf("PostNetworkContainersRequest.Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestCreateNetworkContainerRequest_SkipDefaultRoutes(t *testing.T) {
	tests := []struct {
		name     string
		req      CreateNetworkContainerRequest
		expected bool
	}{
		{
			name: "SkipDefaultRoutesTrue",
			req: CreateNetworkContainerRequest{
				NetworkContainerid: "f47ac10b-58cc-0372-8567-0e02b2c3d479",
				SkipDefaultRoutes:  true,
			},
			expected: true,
		},
		{
			name: "SkipDefaultRoutesFalse",
			req: CreateNetworkContainerRequest{
				NetworkContainerid: "f47ac10b-58cc-0372-8567-0e02b2c3d479",
				SkipDefaultRoutes:  false,
			},
			expected: false,
		},
		{
			name: "SkipDefaultRoutesIgnored",
			req: CreateNetworkContainerRequest{
				NetworkContainerid: "f47ac10b-58cc-0372-8567-0e02b2c3d479",
			},
			expected: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, tt.req.SkipDefaultRoutes, "SkipDefaultRoutes value should match expected")
		})
	}
}
