package mcpserver_test

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/Fre0ddy1/Agent-Email-mcp/internal/mcpserver"
)

func TestSkillDocInSync(t *testing.T) {
	root := filepath.Join("..", "..")
	skillPath := filepath.Join(root, "skills", "mailmcp", "SKILL.md")
	data, err := os.ReadFile(skillPath)
	if err != nil {
		t.Fatalf("read %s: %v", skillPath, err)
	}
	content := string(data)

	// Extract tools documented between <!-- TOOLS_START --> and <!-- TOOLS_END -->
	startIdx := strings.Index(content, "<!-- TOOLS_START -->")
	endIdx := strings.Index(content, "<!-- TOOLS_END -->")
	if startIdx < 0 || endIdx < 0 || endIdx <= startIdx {
		t.Fatalf("SKILL.md missing <!-- TOOLS_START --> ... <!-- TOOLS_END --> markers")
	}
	section := content[startIdx:endIdx]

	re := regexp.MustCompile("(?m)^###\\s+`([a-z0-9_]+)`\\s*$")
	matches := re.FindAllStringSubmatch(section, -1)
	docTools := make([]string, 0, len(matches))
	for _, m := range matches {
		docTools = append(docTools, m[1])
	}

	regTools := append([]string(nil), mcpserver.RegisteredToolNames()...)
	sort.Strings(docTools)
	sort.Strings(regTools)

	if strings.Join(docTools, ",") != strings.Join(regTools, ",") {
		t.Fatalf("SKILL.md tool list out of sync with runtime:\n  doc:     %v\n  runtime: %v", docTools, regTools)
	}

	// If an openclaw-skill copy exists, verify byte-for-byte equality
	ocPath := filepath.Join(root, "openclaw-skill", "mailmcp", "SKILL.md")
	if ocData, err := os.ReadFile(ocPath); err == nil {
		if !bytes.Equal(data, ocData) {
			t.Fatalf("%s differs from %s; keep copies synchronized", ocPath, skillPath)
		}
	}
}
