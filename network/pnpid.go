package network

import (
	"regexp"

	"github.com/pkg/errors"
)

// PnPID is a Windows Plug and Play device instance ID, for example
// PCI\VEN_15B3&DEV_101A&SUBSYS_019015B3&REV_00\5&1A2B3C4D&0&0.
// Use ParsePnPID to make a PnPID from untrusted input.
type PnPID string

// maxPnPIDLen is MAX_DEVICE_ID_LEN from cfgmgr32.h.
const maxPnPIDLen = 200

var (
	pnpIDPattern = regexp.MustCompile(`^[A-Za-z0-9_&.#{}\\-]+$`)

	ErrInvalidPnPID = errors.New("invalid PnP device instance ID")
)

// ParsePnPID returns s as a PnPID. It returns an error if s has characters
// that are not valid in a device instance ID.
func ParsePnPID(s string) (PnPID, error) {
	if len(s) > maxPnPIDLen || !pnpIDPattern.MatchString(s) {
		return "", errors.Wrapf(ErrInvalidPnPID, "%q", s)
	}
	return PnPID(s), nil
}
