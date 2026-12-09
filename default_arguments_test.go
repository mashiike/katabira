package katabira

import (
	"context"
	"io"
)

func runProject(ctx context.Context, project string, input io.Reader, stdout io.Writer) error {
	return runProjectWithResume(ctx, project, input, stdout, "")
}

func runProjectWithResume(ctx context.Context, project string, input io.Reader, stdout io.Writer, resumeID string) error {
	return runProjectWithOptions(ctx, project, input, stdout, resumeID, "", "")
}

func runProjectWithOptions(ctx context.Context, project string, input io.Reader, stdout io.Writer, resumeID, profilesPath, profileName string) error {
	return runProjectWithTag(ctx, project, input, stdout, resumeID, profilesPath, profileName, "", "")
}

func resolveNodeConfigs(nodes map[string]*node, tree *nodeConfigTree, profile *selectedProfile) error {
	return resolveNodeConfigsFor(nodes, tree, profile, func(*node) bool { return true })
}
