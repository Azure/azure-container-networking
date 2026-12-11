// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package state

func decodeCompatibleJSON(data []byte, destination any) error {
	return decodeStrictJSON(data, destination)
}
