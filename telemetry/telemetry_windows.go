// Copyright 2017 Microsoft. All rights reserved.
// MIT License

package telemetry

import (
	"fmt"
	"runtime"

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
	report.OSDetails.OSVersion = fmt.Sprintf("Microsoft Windows [Version %d.%d.%d]", v.MajorVersion, v.MinorVersion, v.BuildNumber)
}
