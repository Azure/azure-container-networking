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
			},
		},
		{
			name: "CNS 1.9 pod with version",
			b:    []byte(`{"PodInfraContainerID":"abcdef","PodInterfaceID":"abcdef-eth0","Version":2}`),
			want: &podInfo{PodInfraContainerID: "abcdef", PodInterfaceID: "abcdef-eth0"},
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
	const (
		infraID     = "abcdef"
		interfaceID = infraID + "-eth0"
	)
	tests := []struct {
		name    string
		req     IPConfigsRequest
		want    PodInfo
		wantErr bool
	}{
		{
			name: "full req",
			req: IPConfigsRequest{
				PodInterfaceID:      interfaceID,
				InfraContainerID:    infraID,
				OrchestratorContext: []byte(`{"PodName":"pod","PodNamespace":"namespace"}`),
			},
			want: &podInfo{
				KubernetesPodInfo: KubernetesPodInfo{
					PodName:      "pod",
					PodNamespace: "namespace",
				},
				PodInterfaceID:      interfaceID,
				PodInfraContainerID: infraID,
			},
		},
		{
			name: "empty interface id",
			req: IPConfigsRequest{
				InfraContainerID:    infraID,
				OrchestratorContext: []byte(`{"PodName":"pod","PodNamespace":"namespace"}`),
			},
			want: NewPodInfo(infraID, "", "pod", "namespace"),
		},
		{
			name: "empty infra container id",
			req: IPConfigsRequest{
				PodInterfaceID:      interfaceID,
				OrchestratorContext: []byte(`{"PodName":"pod","PodNamespace":"namespace"}`),
			},
			wantErr: true,
		},
		{
			name:    "invalid orchestrator context",
			req:     IPConfigsRequest{OrchestratorContext: []byte(`{{}`)},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NewPodInfoFromIPConfigsRequest(tt.req)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			if assert.NoError(t, err) {
				assert.Equal(t, tt.want, got)
				assert.Equal(t, tt.req.InfraContainerID, got.Key())
			}
		})
	}
}

func TestParseNetworkContainerID(t *testing.T) {
	t.Parallel()
	const id = "f47ac10b-58cc-0372-8567-0e02b2c3d479"
	for _, tt := range []struct{ name, input string }{
		{"plain", id},
		{"Swift", SwiftPrefix + id},
		{"braces", "{" + id + "}"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseNetworkContainerID(tt.input)
			assert.NoError(t, err)
			assert.Equal(t, id, got.String())
		})
	}
	_, err := ParseNetworkContainerID("x" + id + "y")
	assert.ErrorIs(t, err, ErrInvalidNCID)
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
