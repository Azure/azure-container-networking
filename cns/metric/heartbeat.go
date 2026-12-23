// Copyright 2018 Microsoft. All rights reserved.
// MIT License

package metric

import (
	"context"
	"strconv"
	"time"

	"github.com/Azure/azure-container-networking/aitelemetry"
	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/logger"
	"github.com/Azure/azure-container-networking/cns/types"
)

// SendHeartBeat emits node metrics and includes HomeAZ when a reader is available.
func SendHeartBeat(ctx context.Context, heartbeatInterval time.Duration, getHomeAZ func(context.Context) cns.GetHomeAzResponse) {
	ticker := time.NewTicker(heartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			metric := aitelemetry.Metric{
				Name: logger.HeartBeatMetricStr,
				// This signifies 1 heartbeat is sent. Sum of this metric will give us number of heartbeats received
				Value:            1.0,
				CustomDimensions: make(map[string]string),
			}
			if getHomeAZ != nil {
				getHomeAzResp := getHomeAZ(ctx)
				switch getHomeAzResp.Response.ReturnCode { //nolint:exhaustive // ignore exhaustive types check
				case types.Success:
					metric.CustomDimensions[logger.IsAZRSupportedStr] = strconv.FormatBool(getHomeAzResp.HomeAzResponse.IsSupported)
					metric.CustomDimensions[logger.HomeAZStr] = strconv.FormatUint(uint64(getHomeAzResp.HomeAzResponse.HomeAz), 10)
					metric.CustomDimensions[logger.IsAZRDualStackFixPresentStr] = strconv.FormatBool(getHomeAzResp.HomeAzResponse.NmaAppliedTheIPV6Fix)
				default:
					metric.CustomDimensions[logger.HomeAZErrorCodeStr] = getHomeAzResp.Response.ReturnCode.String()
					metric.CustomDimensions[logger.HomeAZErrorMsgStr] = getHomeAzResp.Response.Message
				}
			}
			logger.SendMetric(metric)
		}
	}
}
