package service

import (
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v2"
)

// ===== SKILL.md 扫描与解析 =====
//
// 每个 skill 一个子目录，内含 SKILL.md：
//   ---
//   name: oom-troubleshooting
//   description: Java 服务 OOM 排查流程
//   ---
//   ## Goal / ## Workflow / ## Synthesize Findings / ## Recommended Remediation Steps
//
// 本文件只负责「读盘并解析出 name/description」；skill 的启用、增删、内置同步在
// agent_skill_store.go，调用则完全交给 Claude Agent SDK 的原生 skill 机制（options.skills）——
// 平台不再往 system prompt 注入 catalog，也不再提供 fetch_skill 工具。

// AgentSkill 一个可加载的 runbook/skill
type AgentSkill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	path        string // SKILL.md 绝对路径（不进 JSON）
}

// ScanAgentSkills 扫描 skillsDir 下最多两层深的 SKILL.md。目录不存在返回空（不视为错误）。
func ScanAgentSkills(skillsDir string) []AgentSkill {
	var skills []AgentSkill
	seen := map[string]bool{}
	for _, depth := range []string{"*", "*/*"} {
		matches, _ := filepath.Glob(filepath.Join(skillsDir, depth, "SKILL.md"))
		for _, path := range matches {
			skill, err := parseAgentSkillFile(path)
			if err != nil || seen[skill.Name] {
				continue
			}
			seen[skill.Name] = true
			skills = append(skills, skill)
		}
	}
	return skills
}

// parseAgentSkillFile 解析 SKILL.md 的 YAML frontmatter（--- 之间的 name/description）
func parseAgentSkillFile(path string) (AgentSkill, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return AgentSkill{}, err
	}
	content := string(data)
	if !strings.HasPrefix(content, "---") {
		return AgentSkill{}, errString(path + ": 缺少 frontmatter")
	}
	rest := content[3:]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return AgentSkill{}, errString(path + ": frontmatter 未闭合")
	}
	fm := struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
	}{}
	if err := yaml.Unmarshal([]byte(rest[:end]), &fm); err != nil {
		return AgentSkill{}, err
	}
	name := strings.TrimSpace(fm.Name)
	if name == "" {
		// 默认取目录名
		name = filepath.Base(filepath.Dir(path))
	}
	return AgentSkill{Name: name, Description: strings.TrimSpace(fm.Description), path: path}, nil
}
