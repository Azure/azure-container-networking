//go:build !linux

package ipamtls

import "errors"

func (Config) Prepare(string, bool) (*Credentials, error) {
	return nil, errors.New("IPAM mTLS requires Linux")
}
