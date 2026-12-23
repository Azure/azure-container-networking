//go:build !linux

package ipamtls

import "errors"

func Prepare(Files, bool) (Credentials, error) {
	return Credentials{}, errors.New("IPAM mTLS requires Linux")
}
