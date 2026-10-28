package contract

import (
	"html/template"
	"testing"

	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testView 构造一份覆盖全部版面要素的视图。
func testView() contractView {
	return contractView{
		SellerLegalName: template.HTML(sellerLegalName),
		PaymentTerms:    template.HTML(paymentTerms),
		DeliveryTerms:   template.HTML(deliveryTerms),
		BuyerName:       "Acme Ceramics Ltd.",
		BuyerAddress:    "123 Harbor Road, Rotterdam",
		SalesName:       "Zhang Sales",
		ContractDate:    "2026-10-21",
		Items: []contractItemView{
			{ProductName: "Dinner Plate", Specification: "10 inch, white", Quantity: 100, UnitPrice: "2.50", Subtotal: "250.00"},
			{ProductName: "Coffee Mug", Specification: "350ml, blue", Quantity: 50, UnitPrice: "3.00", Subtotal: "150.00"},
		},
		Discount:        "50.00",
		TotalAmount:     "350.00",
		Deposit:         "105.00",
		Balance:         "245.00",
		QualityStandard: commonv1.QualityStandard_name[int32(commonv1.QualityStandard_QUALITY_STANDARD_SGS)],
	}
}

// TestExecuteContractTemplate_Escaping 覆盖 GC38：合同 HTML 视同出库，
// 用户可控输入（买方名 / 地址 / 产品名 / 规格等）经 html/template 自动转义。
func TestExecuteContractTemplate_Escaping(t *testing.T) {
	view := testView()
	view.BuyerName = `<script>alert(1)</script>`

	out, err := executeContractTemplate(view)
	require.NoError(t, err)

	assert.NotContains(t, out, "<script>alert(1)</script>", "未转义脚本不得出现")
	assert.Contains(t, out, "&lt;script&gt;alert(1)&lt;/script&gt;")
}

// TestExecuteContractTemplate_FixedTexts 覆盖 CT2 固定文本登记块：
// 三段冻结文本逐字出现在输出中（参与 canonical_text，改文本即改 document_hash）。
func TestExecuteContractTemplate_FixedTexts(t *testing.T) {
	out, err := executeContractTemplate(testView())
	require.NoError(t, err)

	assert.Contains(t, out, sellerLegalName)
	assert.Contains(t, out, paymentTerms)
	assert.Contains(t, out, deliveryTerms)
}

// TestExecuteContractTemplate_QualityStandardName 覆盖质量等级名称渲染
// （common.v1.QualityStandard_name 数值↔名称唯一源，CT2——不得自建词汇表）。
func TestExecuteContractTemplate_QualityStandardName(t *testing.T) {
	out, err := executeContractTemplate(testView())
	require.NoError(t, err)

	assert.Contains(t, out, "SGS")
}

// TestExecuteContractTemplate_Deterministic 覆盖 canonical_text 确定性：
// 同输入两次执行输出逐字节一致（document_hash 的稳定前提）。
func TestExecuteContractTemplate_Deterministic(t *testing.T) {
	view := testView()
	out1, err := executeContractTemplate(view)
	require.NoError(t, err)
	out2, err := executeContractTemplate(view)
	require.NoError(t, err)

	assert.Equal(t, out1, out2)
}
