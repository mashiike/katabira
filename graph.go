package katabira

import (
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"github.com/coreequip/mermaidascii"
)

func drawProjectGraph(project, focus string, depth int, output io.Writer) error {
	if depth < 0 {
		return fmt.Errorf("graph depth must be zero or greater")
	}
	project, err := filepath.Abs(project)
	if err != nil {
		return err
	}
	nodes, err := discover(project)
	if err != nil {
		return err
	}
	// Dependency discovery needs a run ID for ref values but creates no run files.
	if err := loadNodes(nodes, filepath.Join(project, ".katabira", "runs", "graph")); err != nil {
		return err
	}
	if err := loadNodeSchemas(project, nodes); err != nil {
		return err
	}
	selected, err := graphNeighborhood(nodes, focus, depth)
	if err != nil {
		return err
	}
	source := graphMermaid(nodes, selected, focus)
	drawing, err := mermaidascii.Render(source, mermaidascii.WithMaxWidth(120))
	if err != nil {
		return fmt.Errorf("draw workflow graph: %w", err)
	}
	var text strings.Builder
	text.WriteString(drawing)
	text.WriteString("\n")
	text.WriteString(graphNodeList(nodes, selected))
	text.WriteString(graphDependencyList(nodes, selected))
	_, err = io.WriteString(output, text.String())
	return err
}

func graphNodeList(nodes map[string]*node, selected map[string]bool) string {
	ids := make([]string, 0, len(selected))
	for id := range selected {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var list strings.Builder
	list.WriteString("Nodes:\n")
	for _, id := range ids {
		n := nodes[id]
		fmt.Fprintf(&list, "  %s (%s)", id, n.Kind)
		if description := strings.Join(strings.Fields(n.Description), " "); description != "" {
			fmt.Fprintf(&list, ": %s", description)
		}
		list.WriteByte('\n')
	}
	list.WriteByte('\n')
	return list.String()
}

func graphDependencyList(nodes map[string]*node, selected map[string]bool) string {
	ids := make([]string, 0, len(selected))
	for id := range selected {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var list strings.Builder
	for _, id := range ids {
		deps := make([]string, 0, len(nodes[id].Deps))
		for _, dep := range nodes[id].Deps {
			if selected[dep] {
				deps = append(deps, dep)
			}
		}
		if len(deps) == 0 {
			continue
		}
		if list.Len() == 0 {
			list.WriteString("Dependencies:\n")
		}
		fmt.Fprintf(&list, "  %s <- %s\n", id, strings.Join(deps, ", "))
	}
	return list.String()
}

// graphNeighborhood uses the shortest undirected distance from focus while
// keeping dependency arrows directed in the rendered graph.
func graphNeighborhood(nodes map[string]*node, focus string, depth int) (map[string]bool, error) {
	selected := make(map[string]bool, len(nodes))
	if focus == "" {
		for id := range nodes {
			selected[id] = true
		}
		return selected, nil
	}
	if nodes[focus] == nil {
		return nil, fmt.Errorf("unknown node %q", focus)
	}
	neighbors := make(map[string][]string, len(nodes))
	for id, n := range nodes {
		for _, dep := range n.Deps {
			neighbors[id] = append(neighbors[id], dep)
			neighbors[dep] = append(neighbors[dep], id)
		}
	}
	type item struct {
		id       string
		distance int
	}
	queue := []item{{id: focus}}
	selected[focus] = true
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		if current.distance == depth {
			continue
		}
		for _, next := range neighbors[current.id] {
			if selected[next] {
				continue
			}
			selected[next] = true
			queue = append(queue, item{id: next, distance: current.distance + 1})
		}
	}
	return selected, nil
}

func graphMermaid(nodes map[string]*node, selected map[string]bool, focus string) string {
	ids := make([]string, 0, len(selected))
	for id := range selected {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	aliases := make(map[string]string, len(ids))
	var source strings.Builder
	source.WriteString("flowchart LR\n")
	for i, id := range ids {
		alias := fmt.Sprintf("n%d", i)
		aliases[id] = alias
		label := id
		if id == focus {
			label += " (focus)"
		}
		fmt.Fprintf(&source, "%s[%s]\n", alias, safeMermaidLabel(label))
	}
	for _, id := range ids {
		for _, dep := range nodes[id].Deps {
			if selected[dep] {
				fmt.Fprintf(&source, "%s --> %s\n", aliases[dep], aliases[id])
			}
		}
	}
	return source.String()
}

func safeMermaidLabel(label string) string {
	return strings.NewReplacer("[", "［", "]", "］", "%%", "％％", "\n", " ", "\r", " ").Replace(label)
}
