//go:build !linux

package ipamtls

import "errors"

func (Settings) Prepare(bool) (Credentials, error) {
	return Credentials{}, errors.New("IPAM mTLS requires Linux")
}
