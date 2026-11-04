package contract

import (
	"bytes"
	"fmt"
	"html/template"
)

// CT2 固定文本登记块（需求文档 4.3-4.5-ca-svc.md「CT2 固定文本登记块」为唯一源）：
// 三段文本均参与 canonical_text → 改文本即改新合同的 document_hash；
// 历史合同不受影响（CT2 幂等命中不重渲染、CT3 重算读库内 content），而 voided 合同
// 不可重渲染（CT2 FailedPrecondition），故「同一订单换文本后哈希漂移」在本模块不可达。
// 本块文本一经落地即视为冻结，调整须走需求修订而非代码随手改。
const (
	// sellerLegalName 卖方法定主体 = 平台公司名（登记块明定取值为占位公司名）。
	// 不进 env、不入 GC43、不作 ContractRender 入参——调用方不传。
	sellerLegalName = "CeramicTrade International Co., Ltd."

	// paymentTerms 付款条款（逐字：定金 30% / 尾款减法 / USD / 到分，依据 GC26 / 方案 §5.2 / OR4 / FF9 / OR2）。
	paymentTerms = "Payment: 30% of the total amount is payable as a deposit to confirm this Contract; the balance (total amount minus the deposit) is payable upon the Buyer's acceptance confirmation after shipment. All amounts are in USD, rounded to cents."

	// deliveryTerms 交货条款（逐字：不引入 Incoterms / 风险转移条款——需求全仓未登记该口径）。
	deliveryTerms = "Delivery: the Goods shall be delivered to the delivery address stated in this Contract within the lead time confirmed by the assigned supplier. The quality standard stated in this Contract forms part of the delivery commitment."
)

// defaultMaxContractContentBytes 是渲染产物 2MB 闸门的登记值（CT2「服务端保证 content ≤ 2MB」，
// 超限 → FailedPrecondition）。未导出：仅本包消费。
// 闸门本体是 Service.maxContentBytes 字段（构造时取本常量），测试直接改字段覆盖分支
// ——不用包级 var（并行用例下即成数据竞争）。
const defaultMaxContractContentBytes = 2 << 20

// contractView 是合同模板的渲染视图（版面骨架见 contractTemplateText）。
// 金额字段均为已到分的字符串（formatMoney 产物）；币种由表头与 PaymentTerms 固定文本的
// 「All amounts are in USD」承载（MVP 单币种 USD，GC26 / CT2）。
type contractView struct {
	// 三段冻结常量为受信代码文本，以 template.HTML verbatim 渲染（不转义）——
	// 否则 PaymentTerms 的撇号会被 html/template 转义为 &#39;、与登记文本逐字不符。
	// 用户可控输入（买方名 / 地址 / 产品名 / 规格 / 销售名）仍走自动转义（GC38）。
	SellerLegalName template.HTML
	PaymentTerms    template.HTML
	DeliveryTerms   template.HTML

	BuyerName       string
	BuyerAddress    string
	SalesName       string
	ContractDate    string // UTC 日期部分，格式 2006-01-02（CT2 2026-10-19 登记口径）
	Items           []contractItemView
	Discount        string // 未用券渲染 "0.00"（同一套版面，避免用券与否使 canonical_text 跳行）
	TotalAmount     string
	Deposit         string
	Balance         string
	QualityStandard string // common.QualityStandard_name 映射结果（CT2，服务层填入）
}

// contractItemView 明细行视图。
type contractItemView struct {
	ProductName   string
	Specification string
	Quantity      int32
	UnitPrice     string
	Subtotal      string
}

// contractTemplateText 版面骨架（CT2）：买方主体 → 卖方主体（SellerLegalName 常量）+
// 销售联系人 → 合同日期 → 明细表 → 优惠减免行 → 总额 → 定金 / 尾款 → PaymentTerms →
// 质量等级名称行 → DeliveryTerms。金额一律两位小数、无千分位。
const contractTemplateText = `<!DOCTYPE html>
<html>
<head>
<meta charset="utf-8">
<title>Sales Contract</title>
</head>
<body>
<h1>Sales Contract</h1>
<p>Buyer: {{.BuyerName}}</p>
<p>Delivery Address: {{.BuyerAddress}}</p>
<p>Seller: {{.SellerLegalName}}</p>
<p>Sales Contact: {{.SalesName}}</p>
<p>Contract Date: {{.ContractDate}}</p>
<table>
<tr><th>Product</th><th>Specification</th><th>Quantity</th><th>Unit Price (USD)</th><th>Subtotal (USD)</th></tr>
{{range .Items}}<tr><td>{{.ProductName}}</td><td>{{.Specification}}</td><td>{{.Quantity}}</td><td>{{.UnitPrice}}</td><td>{{.Subtotal}}</td></tr>
{{end}}</table>
<p>Discount: USD {{.Discount}}</p>
<p>Total Amount: USD {{.TotalAmount}}</p>
<p>Deposit (30%): USD {{.Deposit}}</p>
<p>Balance: USD {{.Balance}}</p>
<p>{{.PaymentTerms}}</p>
<p>Quality Standard: {{.QualityStandard}}</p>
<p>{{.DeliveryTerms}}</p>
</body>
</html>
`

// contractTemplate 在包初始化期 Must 编译——模板语法错误属代码缺陷，启动即败。
// MR116：紧随其依赖的 contractTemplateText 定义，使用它的函数排在其后（定义在前、使用在后）。
var contractTemplate = template.Must(template.New("contract").Parse(contractTemplateText))

// executeContractTemplate 渲染合同 HTML。html/template 对用户可控输入自动转义（GC38：
// 合同 HTML 视同出库）；模板输出字节串即 canonical_text（CT2，逐字节原文、无后处理）。
func executeContractTemplate(view contractView) (string, error) {
	var buf bytes.Buffer
	if err := contractTemplate.Execute(&buf, view); err != nil {
		return "", fmt.Errorf("contract: execute template: %w", err)
	}
	return buf.String(), nil
}
