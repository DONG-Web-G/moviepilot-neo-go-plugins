package main

import (
	"fmt"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func emptyParentWarningCount(states []TaskState) int {
	count := 0
	for _, st := range states {
		if strings.TrimSpace(st.ParentWarning) != "" {
			count++
		}
	}
	return count
}

func storageMoveDisplayError(res *pluginsdk.StorageMoveResponse) string {
	if res == nil {
		return "宿主返回空移动结果"
	}
	if strings.TrimSpace(res.Message) != "" {
		return res.Message
	}
	return fmt.Sprintf("移动失败（错误=%d，冲突=%d）", res.ErrorCount, res.ConflictCount)
}
