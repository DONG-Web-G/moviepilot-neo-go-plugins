package main

import (
	"context"
	"testing"
)

// 数据页自定义前端直接消费结构化 pageRows（当前筛选+排序后的行）；保留 page 组件树兼容上游。
func TestStatePageRowsFollowFilterAndSort(t *testing.T) {
	host := stateFixtureHost()
	p := newTestPlugin(host)
	p.cfg = Config{DonorSites: []string{"DonorSite"}}

	// 默认 all/retention。
	st, err := p.buildState(context.Background())
	if err != nil {
		t.Fatalf("buildState: %v", err)
	}
	if len(st.PageRows) != len(st.Rows) || len(st.PageRows) != 4 {
		t.Fatalf("default pageRows=%d rows=%d want 4", len(st.PageRows), len(st.Rows))
	}
	if st.PageRows[0].StatusKey != "retained" {
		t.Fatalf("retention sort should put retained first, got %s", st.PageRows[0].StatusKey)
	}

	// 筛选 unretained + 按上传量排序。
	if err := p.setPageFilterState(context.Background(), filterUnretained, sortUpload); err != nil {
		t.Fatalf("setPageFilterState: %v", err)
	}
	st, err = p.buildState(context.Background())
	if err != nil {
		t.Fatalf("buildState: %v", err)
	}
	if st.Filter != filterUnretained || st.Sort != sortUpload {
		t.Fatalf("filter/sort mismatch: %s/%s", st.Filter, st.Sort)
	}
	if len(st.PageRows) != st.Summary.Unretained {
		t.Fatalf("pageRows=%d want unretained=%d", len(st.PageRows), st.Summary.Unretained)
	}
	for _, row := range st.PageRows {
		if row.StatusKey != filterUnretained {
			t.Fatalf("unexpected status in filtered pageRows: %+v", row)
		}
	}
}
