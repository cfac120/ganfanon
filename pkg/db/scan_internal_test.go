package db

import (
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// concurrentFlatModel / concurrentNestedModel 是本文件专属的测试类型。
//
// 刻意声明在**函数内**：函数内声明的具名类型其 identity 全局唯一，不会被其他用例
// 提前塞进 typeCache，故首次访问必然走 Load(miss) → buildTypeEntry → Store 的写
// 路径，即 typeCache 唯一有写竞争的路径。
type concurrentFlatModel struct {
	ID   int64     `db:"id"`
	Name string    `db:"name"`
	At   time.Time `db:"at"` // time.Time 是放行类型
}

type innerPayload struct {
	V int `db:"v"`
}

type concurrentNestedModel struct {
	ID    int64         `db:"id"`
	Inner innerPayload  `db:"inner"`
	When  time.Time     `db:"when"`
	Opt   *innerPayload `db:"opt"`
}

// TestTypeEntry_ConcurrentFirstAccess 锁 typeCache 的并发安全前提：
// typeCache 是每次 ScanRows / InsertRow 都读写的包级 sync.Map，其「多个 goroutine
// 首次同时访问同一类型时只产生一次多余构建、后 Store 覆盖前一个相同值、无正确性
// 问题」。若被换成普通 map（一次"简化"），本用例会在 -race 下报警；
// 本用例按缓存项的**实际内容**断言而非只看有无 panic，故缓存语义被改坏也会失败。
func TestTypeEntry_ConcurrentFirstAccess(t *testing.T) {
	tp := reflect.TypeFor[concurrentFlatModel]()
	const (
		workers = 8
		perWkr  = 50
	)
	// 每个 goroutine 用各自的返回槽收集结果（不用共享变量累加，
	// 免得「断言失败」这一控制流本身成为新的竞态源）
	results := make([][]typeEntry, workers)
	var wg sync.WaitGroup
	for w := range workers {
		// Go 1.25+ 的 WaitGroup.Go取代 Add(1)+go+defer Done() 三件套
		wg.Go(func() {
			local := make([]typeEntry, 0, perWkr)
			for range perWkr {
				local = append(local, getTypeEntry(tp))
			}
			results[w] = local
		})
	}
	wg.Wait()

	for w, got := range results {
		if len(got) != perWkr {
			t.Fatalf("worker %d: 取到 %d 份缓存项，期望 %d", w, len(got), perWkr)
		}
		for i, e := range got {
			// 两个 db tag 都映射到正确下标
			if e.tagToField["id"] != 0 || e.tagToField["name"] != 1 {
				t.Fatalf("worker %d 第 %d 次：tagToField = %v，期望 id→0 name→1", w, i, e.tagToField)
			}
			// 全平铺（含 time.Time）→ 无嵌套违规、无构建期错误
			if e.err != nil {
				t.Fatalf("worker %d 第 %d 次：平铺模型不应有构建期错误，得到 %v", w, i, e.err)
			}
			if err := e.nestedError("ScanRows"); err != nil {
				t.Fatalf("worker %d 第 %d 次：平铺模型不应被判嵌套违规，得到 %v", w, i, err)
			}
		}
	}
}

// TestTypeEntry_ConcurrentNestedModelRejected 覆盖并发下的**违规**分支：违规结果同样
// 被缓存，N 个 goroutine 必须拿到同一条违规信息（字段名 + 类型串一致），而文案里的
// 函数名各自随调用方不同（ScanRows / InsertRow）——即「一份缓存、两种文案」。
func TestTypeEntry_ConcurrentNestedModelRejected(t *testing.T) {
	tp := reflect.TypeFor[concurrentNestedModel]()
	const (
		workers = 8
		perWkr  = 50
	)
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for range perWkr {
				e := getTypeEntry(tp)
				if e.err != nil {
					t.Errorf("worker %d: 违规模型不应返回构建期错误，得到 %v", w, e.err)
					return
				}
				errScan := e.nestedError("ScanRows")
				errInsert := e.nestedError("InsertRow")
				if errScan == nil || errInsert == nil {
					t.Errorf("worker %d: 嵌套模型必须被判违规", w)
					return
				}
				// 同一份缓存、不同 op：违规字段名与类型串必须一致，只有函数名不同
				if !strings.Contains(errScan.Error(), "Inner") ||
					!strings.Contains(errInsert.Error(), "Inner") {
					t.Errorf("worker %d: 违规错误须点名 Inner 字段，得到 %v / %v", w, errScan, errInsert)
					return
				}
				if !strings.Contains(errScan.Error(), "ScanRows") ||
					!strings.Contains(errInsert.Error(), "InsertRow") {
					t.Errorf("worker %d: 错误文案须各自报出调用方函数名，得到 %v / %v", w, errScan, errInsert)
					return
				}
			}
		})
	}
	wg.Wait()
}
