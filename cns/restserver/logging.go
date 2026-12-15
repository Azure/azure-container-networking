package restserver

import (
	"github.com/Azure/azure-container-networking/cns/types"
	"go.uber.org/zap"
)

func (service *HTTPRestService) log() *zap.Logger {
	if service.Service != nil && service.Service.Service != nil && service.Logger != nil {
		return service.Logger
	}
	return zap.L()
}

func (service *HTTPRestService) logRequest(operation string, request any, err error) {
	level := zap.InfoLevel
	if err != nil {
		level = zap.ErrorLevel
	}
	service.log().Log(level, "request", zap.String("operation", operation), zap.Any("request", request), zap.Error(err))
}

func (service *HTTPRestService) logResponse(operation string, request, response any, code types.ResponseCode, err error) {
	level := zap.InfoLevel
	if err != nil || code != types.Success {
		level = zap.ErrorLevel
	}
	fields := []zap.Field{zap.String("operation", operation), zap.Stringer("code", code), zap.Any("response", response), zap.Error(err)}
	if request != nil {
		fields = append(fields, zap.Any("request", request))
	}
	service.log().Log(level, "response", fields...)
}
