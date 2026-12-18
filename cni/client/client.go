package client

import (
	"fmt"
	"strings"

	"github.com/Azure/azure-container-networking/platform"
	semver "github.com/hashicorp/go-version"
	"github.com/pkg/errors"
	utilexec "k8s.io/utils/exec"
)

type client struct {
	exec utilexec.Interface
}

var ErrSemVerParse = errors.New("error parsing version")

func New(exec utilexec.Interface) *client {
	return &client{exec: exec}
}

func (c *client) GetVersion() (*semver.Version, error) {
	cmd := c.exec.Command(platform.CNIBinaryPath, "-v")
	cmd.SetDir(CNIExecDir)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("failed to get Azure CNI version with err: [%w], output: [%s]", err, string(output))
	}

	res := strings.Fields(string(output))

	if len(res) != 4 {
		return nil, fmt.Errorf("Unexpected Azure CNI Version formatting: %v", output)
	}

	version, versionErr := semver.NewVersion(res[3])
	if versionErr != nil {
		return nil, errors.Wrap(ErrSemVerParse, versionErr.Error())
	}

	return version, nil
}
