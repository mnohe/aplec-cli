package core

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mnohe/aplec/integrations/skills"
)

const trackingSkillPath = ".agents/skills/aplec-tracking/SKILL.md"
const trackingBundlePath = ".agents/skills/aplec-tracking/bundle.json"
const trackingDiscovery = "\n<!-- aplec-tracking:start -->\nUse [.agents/skills/aplec-tracking/SKILL.md](.agents/skills/aplec-tracking/SKILL.md) when discussing product intent, reconciling implementation work or inspecting Aplec evidence in this database. Use the installed Aplec CLI for managed changes.\n<!-- aplec-tracking:end -->\n"

type trackingBundle struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

func trackingHash(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }

// installTrackingBundle only updates an intact bundle; authored local content
// remains untouched. It edits an isolated canonical tree, never live files.
func installTrackingBundle(files map[string]canonicalFile, upgrade bool) error {
	file, present := files[trackingSkillPath]
	if present && file.Mode != "100644" {
		return fmt.Errorf("tracking skill must be a regular file")
	}
	if !present || upgrade {
		if present {
			var previous trackingBundle
			manifest, ok := files[trackingBundlePath]
			if !ok || json.Unmarshal(manifest.Data, &previous) != nil || previous.Version == "custom" || trackingHash(file.Data) != previous.SHA256 {
				return fmt.Errorf("tracking skill is locally customised; preserve and review it before upgrading")
			}
		}
		files[trackingSkillPath] = canonicalFile{Mode: "100644", Data: []byte(skills.Tracking)}
		manifest, _ := json.MarshalIndent(trackingBundle{Version: skills.Version, SHA256: trackingHash([]byte(skills.Tracking))}, "", "  ")
		files[trackingBundlePath] = canonicalFile{Mode: "100644", Data: append(manifest, '\n')}
	} else if _, ok := files[trackingBundlePath]; !ok {
		manifest, _ := json.Marshal(trackingBundle{Version: "custom", SHA256: trackingHash(file.Data)})
		files[trackingBundlePath] = canonicalFile{Mode: "100644", Data: append(manifest, '\n')}
	}
	guide, exists := files["AGENTS.md"]
	if exists && guide.Mode != "100644" {
		return fmt.Errorf("database AGENTS.md must be a regular file")
	}
	if !strings.Contains(string(guide.Data), "<!-- aplec-tracking:start -->") {
		guide.Mode = "100644"
		guide.Data = append(append([]byte(nil), guide.Data...), []byte(trackingDiscovery)...)
		files["AGENTS.md"] = guide
	}
	return nil
}
