package service

import "time"

// shanghaiLocation 经可替换 loader 解析 Asia/Shanghai（GC28 ④：内部调度一律北京时间；
// loader 为变量使测试可注入非法 TZ 锁 fail-fast 口径）。
var shanghaiLoader = time.LoadLocation

// ShanghaiLocation 返回 Asia/Shanghai 时区（启动期一次调用，失败 fail-fast——GC28 ④，
// K8s 镜像必含 tzdata，失败即环境缺陷、不得静默回退 UTC）。
func ShanghaiLocation() *time.Location {
	loc, err := shanghaiLoader("Asia/Shanghai")
	if err != nil {
		panic("product-svc: load Asia/Shanghai: " + err.Error())
	}
	return loc
}
