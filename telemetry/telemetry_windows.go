// Copyright 2017 Microsoft. All rights reserved.
// MIT License

package telemetry

import (
	"fmt"
	"runtime"

	"github.com/Microsoft/hcsshim/osversion"
	"go.uber.org/zap"
	"golang.org/x/sys/windows"
)

type MemInfo struct {
	MemTotal uint64
	MemFree  uint64
}

type DiskInfo struct {
	DiskTotal uint64
	DiskFree  uint64
}

func getMemInfo() (*MemInfo, error) {
	return nil, nil
}

func getDiskInfo(path string) (*DiskInfo, error) {
	return nil, nil
}

func (report *CNIReport) GetSystemDetails() {
	report.SystemDetails = SystemInfo{}
}

func (report *CNIReport) GetOSDetails() {
	report.OSDetails = OSInfo{OSType: runtime.GOOS}
	v := windows.RtlGetVersion()
	version := fmt.Sprintf("%d.%d.%d", v.MajorVersion, v.MinorVersion, v.BuildNumber)
	revision, err := osversion.BuildRevision()
	if err == nil {
		version = fmt.Sprintf("%s.%d", version, revision)
	} else if report.Logger != nil {
		report.Logger.Warn("cannot read Windows build revision", zap.Error(err))
	}
	report.OSDetails.OSVersion = fmt.Sprintf("Microsoft Windows [Version %s]", version)
}
