package service

import (
	"sync"
	"time"
)

// shanghaiLocOnce / shanghaiLocation 业务时区单例。
// GC28 ④ / GC17 附表 A：「次日零点」TTL 族与每日定时任务时刻一律按 Asia/Shanghai
// 计算——部署时区（容器默认 UTC）≠ 业务时区，缺省 time.Local 会让解锁时刻系统性偏移。
var (
	shanghaiLocOnce  sync.Once
	shanghaiLocation *time.Location
)

// ShanghaiLocation 返回业务时区 Asia/Shanghai（GC28 ④ / GC17 附表 A：
// 「次日零点」TTL 族与每日定时任务时刻一律按此时区计算——部署时区（容器默认
// UTC）≠ 业务时区，缺省 time.Local 会让解锁时刻系统性偏移 8 小时）。
// tzdata 缺失时回退固定偏移 +8h（GC40：运行镜像已含 tzdata，此为兜底）。
func ShanghaiLocation() *time.Location {
	shanghaiLocOnce.Do(func() {
		loc, err := time.LoadLocation("Asia/Shanghai")
		if err != nil {
			loc = time.FixedZone("Asia/Shanghai", 8*60*60)
		}
		shanghaiLocation = loc
	})
	return shanghaiLocation
}

// shanghaiLoc ShanghaiLocation 的包内别名（包内调用点共用同一单例）。
func shanghaiLoc() *time.Location { return ShanghaiLocation() }
