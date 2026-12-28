//go:build !linux

package ipamtls

import "fmt"

func Prepare(Files, bool) (Credentials, error) {
	return Credentials{}, fmt.Errorf("%w: IPAM mTLS requires Linux", ErrInvalidConfig)
}
