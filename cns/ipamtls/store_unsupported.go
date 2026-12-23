//go:build !linux

package ipamtls

import "errors"

func Prepare(Settings, bool, string) (Credentials, error) {
	return Credentials{}, errors.New("ipamtls: IPAM mTLS requires Linux")
}
