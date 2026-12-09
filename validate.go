package katabira

import (
	"context"
	"fmt"
	"io"
)

// validateProject checks project as katabira run and katabira serve check it
// before they start, without running any node: every node is prepared and
// its provider built as for katabira run without a tag, and when katabira.yml
// has endpoints, every endpoint is prepared and checked as for serve. It needs
// the same credentials and environment variables as run and serve.
func validateProject(ctx context.Context, project, profilesPath, profileName string, stdout io.Writer) error {
	plan, err := prepareProject(ctx, project, profilesPath, profileName, "", "", "validate", false)
	if err != nil {
		return err
	}
	plan.profile.closeProviders()
	if len(plan.cfg.Endpoints) > 0 {
		server, err := prepareServer(ctx, project, profilesPath, profileName)
		if err != nil {
			return err
		}
		server.close()
	}
	_, err = fmt.Fprintf(stdout, "valid: %d nodes, %d endpoints\n", len(plan.order), len(plan.cfg.Endpoints))
	return err
}
