package testkit

import (
	"context"
	"fmt"
	"time"
)

// RecordL18Retrieval 校验一次已返回的审计检索结果并登记到本轮证据。
func (k *Kit) RecordL18Retrieval(docs []map[string]any, service, action, result string, locator map[string]string) error {
	if len(docs) == 0 {
		return fmt.Errorf("L18 %s/%s 检索结果为空", service, action)
	}
	if service == "" || action == "" || result == "" {
		return fmt.Errorf("L18 登记缺 service/action/result")
	}
	if err := CheckAuditL17(docs); err != nil {
		return err
	}
	first := docs[0]
	if first["service"] != service || first["action"] != action || first["result"] != result {
		return fmt.Errorf("L18 %s/%s 首条结果的 service/action/result 不符", service, action)
	}
	if err := checkAuditLocator(locator); err != nil {
		return err
	}
	return k.SaveState(StateCurrent, "l18_retrieval", service+"/"+action, map[string]any{
		"service": service, "action": action, "locator": locator, "result": result, "fields_l17_ok": true,
	})
}

// VerifyL18Audit 按本轮定位键有界检索一条 L18 审计，校验期望 result 后登记证据。
func (k *Kit) VerifyL18Audit(ctx context.Context, what, businessID string, must map[string]string, since time.Time, result string) error {
	service, action := must["service"], must["action"]
	if service == "" || action == "" {
		return fmt.Errorf("L18 %s 检索必须指定 service 与 action", what)
	}
	docs, err := k.WaitAuditLog(ctx, what, businessID, must, since, 1, AsyncConvergeBudget)
	if err != nil {
		return err
	}
	return k.RecordL18Retrieval(docs, service, action, result, must)
}
