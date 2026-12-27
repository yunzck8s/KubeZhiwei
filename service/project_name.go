package service

import (
	"os"
	"strings"
)

// ProjectName 返回告警与通知中附带的现场/项目名称，由 KUBEA_PROJECT_NAME 配置，未配置时为空。
func ProjectName() string {
	return strings.TrimSpace(os.Getenv("KUBEA_PROJECT_NAME"))
}
