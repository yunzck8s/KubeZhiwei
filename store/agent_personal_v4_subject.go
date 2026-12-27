package store

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	preferenceStart      = regexp.MustCompile(`^(?:(?:以后|今后|请记住|记住|更正记忆|从现在起)[，,：:\s]*)+`)
	preferenceAssignment = regexp.MustCompile(`约定是|约定为|变更为|改成|改为|更正为|调整为|改名为|换成|设为|叫做|叫作|称作|称为|指代|指的是|是|叫`)
)

// PreferenceSubject recognizes a single explicit assignment. The same explicit preference can get different model-generated keys.
// Compare the complete left-hand side of one literal assignment only.
// No title similarity, inferred synonym or partial resource-name match.
func PreferenceSubject(content string) (string, bool) {
	line := strings.Trim(strings.TrimSpace(content), "。！!；;.")
	line = strings.TrimSpace(preferenceStart.ReplaceAllString(line, ""))
	if strings.ContainsAny(line, "。！!；;，,\n") {
		return "", false
	}
	parts := preferenceAssignment.FindAllStringIndex(line, -1)
	if len(parts) != 1 {
		return "", false
	}
	a, b := parts[0][0], parts[0][1]
	if utf8.RuneCountInString(strings.TrimSpace(line[:a])) < 4 || b >= len(line) {
		return "", false
	}
	switch line[a:b] {
	case "变更为", "改成", "改为", "更正为", "调整为", "改名为", "换成":
		return strings.TrimSpace(line[:a]), true
	}
	return strings.TrimSpace(line[:a]), false
}

// GeneratedFactGuard is evaluated under the owner's write lock. A manual
// record or another extraction may have appeared during the model call.
func (m PersonalMemoryMutation) GeneratedFactGuard(r AgentPersonalMemoryRecord) func(AgentPersonalMemoryRecord) bool {
	if (m.ActorKind != MemorySourceKindAutoExtract && m.ActorKind != MemorySourceKindAgentTool) ||
		(m.Action != "create" && m.Action != "correct" && m.Action != "extend") {
		return nil
	}
	subject, _ := PreferenceSubject(r.Content)
	return func(old AgentPersonalMemoryRecord) bool {
		if old.ID == r.ID || old.ClusterScope != r.ClusterScope || old.NamespaceScope != r.NamespaceScope || old.SameFactKey(r) {
			return false
		}
		if old.EntityKey == "" && strings.EqualFold(old.Title, r.Title) {
			return true
		}
		if subject == "" || r.ClusterScope != "" {
			return false
		}
		prior, _ := PreferenceSubject(old.Content)
		return prior == subject
	}
}
