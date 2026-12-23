package laptop

import (
	"context"
	"fmt"
	"strings"
)

// CLI is a coding tool's command-line program, which updates itself in
// place. Running workers keep the version they started with.
type CLI struct {
	Run  Runner
	Path string
}

// Version is the first word the program prints for --version, which is the
// bare version for both claude ("2.1.357 (Claude Code)") and agy ("1.6.3").
func (c CLI) Version(ctx context.Context) (string, error) {
	out, err := c.Run(ctx, "", c.Path, "--version")
	if err != nil {
		return "", err
	}
	f := strings.Fields(string(out))
	if len(f) == 0 {
		return "", fmt.Errorf("%s --version printed nothing", c.Path)
	}
	return f[0], nil
}

// Update installs the newest release, or does nothing when it is installed.
func (c CLI) Update(ctx context.Context) error {
	_, err := c.Run(ctx, "", c.Path, "update")
	return err
}
