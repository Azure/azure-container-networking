// Copyright 2017 Microsoft. All rights reserved.
// MIT License

package common

import (
	"errors"

	"github.com/Azure/azure-container-networking/cns/logger/v2"
	acn "github.com/Azure/azure-container-networking/common"
	"github.com/Azure/azure-container-networking/server/tls"
	"github.com/Azure/azure-container-networking/store"
	"go.uber.org/zap"
)

// Service implements behavior common to all services.
type Service struct {
	Name        string
	Version     string
	Options     map[string]interface{}
	ErrChan     chan<- error
	Store       store.KeyValueStore
	ChannelMode string
	Logger      *zap.Logger
}

// ServiceAPI defines base interface.
type ServiceAPI interface {
	Init(*ServiceConfig) error
	Start(*ServiceConfig) error
	Stop()
	GetOption(string) interface{}
	SetOption(string, interface{})
}

// ServiceConfig specifies common configuration.
type ServiceConfig struct {
	Telemetry   *logger.Telemetry
	Name        string
	Version     string
	Listener    *acn.Listener
	ErrChan     chan<- error
	Store       store.KeyValueStore
	Server      server
	ChannelMode string
	IPAMSocket  bool
	TLSSettings tls.TlsSettings
	Logger      *zap.Logger
}

// server struct to store primaryInterfaceIP from VM, port where customer provides by -p and temporary flag EnableLocalServer
type server struct {
	PrimaryInterfaceIP string
	Port               string
	EnableLocalServer  bool // TODO: Remove this flag once -c option gets deprecated
}

// NewService creates a new Service object.
func NewService(name, version, channelMode string, store store.KeyValueStore) (*Service, error) {
	zap.S().Debugf("[Azure CNS] Going to create a service object with name: %v. version: %v.", name, version)

	svc := &Service{
		Name:        name,
		Version:     version,
		ChannelMode: channelMode,
		Options:     make(map[string]interface{}),
		Store:       store,
	}

	zap.S().Debugf("[Azure CNS] Finished creating service object with name: %v. version: %v. managed: %s", name, version, channelMode)
	return svc, nil
}

// Initialize initializes the service.
func (service *Service) Initialize(config *ServiceConfig) error {
	if config == nil {
		err := "[Azure CNS Errror] Initialize called with nil ServiceConfig."
		return errors.New(err)
	}

	service.ErrChan = config.ErrChan
	service.Store = config.Store
	service.Version = config.Version
	service.ChannelMode = config.ChannelMode
	service.Logger = config.Logger

	if service.Logger != nil {
		service.Logger.Debug("service initialized", zap.String("name", service.Name), zap.String("channelMode", service.ChannelMode))
	}

	return nil
}

// Uninitialize cleans up the service.
func (service *Service) Uninitialize() {
}

// GetOption gets the option value for the given key.
func (service *Service) GetOption(key string) interface{} {
	return service.Options[key]
}

// SetOption sets the option value for the given key.
func (service *Service) SetOption(key string, value interface{}) {
	service.Options[key] = value
}
