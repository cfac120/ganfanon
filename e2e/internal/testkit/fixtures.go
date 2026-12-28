package testkit

import (
	crand "crypto/rand"
	"crypto/sha1"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"os"
	"regexp"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/google/uuid"
)

// Countries / Languages 内嵌自 pkg/locale（跨服务单一事实源：ISO 3166-1 全量 249 国 / ISO 639-1 13 语言）。
// e2e 是独立 module（GOWORK=off），内嵌副本以保持独立；如 pkg/locale 变更须同步本副本。
var Countries = []string{
	"AD", "AE", "AF", "AG", "AI", "AL", "AM", "AO", "AQ", "AR", "AS", "AT", "AU", "AW", "AX", "AZ",
	"BA", "BB", "BD", "BE", "BF", "BG", "BH", "BI", "BJ", "BL", "BM", "BN", "BO", "BQ", "BR", "BS", "BT", "BV", "BW", "BY", "BZ",
	"CA", "CC", "CD", "CF", "CG", "CH", "CI", "CK", "CL", "CM", "CN", "CO", "CR", "CU", "CV", "CW", "CX", "CY", "CZ",
	"DE", "DJ", "DK", "DM", "DO", "DZ",
	"EC", "EE", "EG", "EH", "ER", "ES", "ET",
	"FI", "FJ", "FK", "FM", "FO", "FR",
	"GA", "GB", "GD", "GE", "GF", "GG", "GH", "GI", "GL", "GM", "GN", "GP", "GQ", "GR", "GS", "GT", "GU", "GW", "GY",
	"HK", "HM", "HN", "HR", "HT", "HU",
	"ID", "IE", "IL", "IM", "IN", "IO", "IQ", "IR", "IS", "IT",
	"JE", "JM", "JO", "JP",
	"KE", "KG", "KH", "KI", "KM", "KN", "KP", "KR", "KW", "KY", "KZ",
	"LA", "LB", "LC", "LI", "LK", "LR", "LS", "LT", "LU", "LV", "LY",
	"MA", "MC", "MD", "ME", "MF", "MG", "MH", "MK", "ML", "MM", "MN", "MO", "MP", "MQ", "MR", "MS", "MT", "MU", "MV", "MW", "MX", "MY", "MZ",
	"NA", "NC", "NE", "NF", "NG", "NI", "NL", "NO", "NP", "NR", "NU", "NZ",
	"OM",
	"PA", "PE", "PF", "PG", "PH", "PK", "PL", "PM", "PN", "PR", "PS", "PT", "PW", "PY",
	"QA",
	"RE", "RO", "RS", "RU", "RW",
	"SA", "SB", "SC", "SD", "SE", "SG", "SH", "SI", "SJ", "SK", "SL", "SM", "SN", "SO", "SR", "SS", "ST", "SV", "SX", "SY", "SZ",
	"TC", "TD", "TF", "TG", "TH", "TJ", "TK", "TL", "TM", "TN", "TO", "TR", "TT", "TV", "TW", "TZ",
	"UA", "UG", "UM", "US", "UY", "UZ",
	"VA", "VC", "VE", "VG", "VI", "VN", "VU",
	"WF", "WS",
	"YE", "YT",
	"ZA", "ZM", "ZW",
}

var Languages = []string{"zh", "en", "es", "de", "ru", "hi", "fr", "id", "pt", "ja", "it", "bn", "ar"}

var runIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,12}$`)

const (
	maxQty        = 2147483647   // CR2②：DB INT UNSIGNED 与合同 int32 上界
	maxOrderItems = 100          // CR2②：订单 1–100 行
	maxCents      = 999999999999 // DECIMAL(12,2)：整数位<=10 + 2 位小数
)

// OrderItem 是订单行 fixture（SKU/MOQ/Qty/单价）。
type OrderItem struct {
	SKU       string
	MOQ       int
	Qty       int
	UnitPrice string
}

// Factory 是随机数据工厂：RunID 命名空间 + 原子序号保证唯一键，随机值满足全部入参约束。
// 禁真实个人信息/邮箱域名/公司名/证书材料（总述 §4.3 纪律 3 / 阶段 3）。
//
// 序号按 RunID 进程级共享：一轮（make e2e / CI 导出单一 E2E_RUN_ID）内多个测试各自 NewFactory，
// 若序号每 Factory 独立计数，无 label 的唯一键（employee_no/client_msg_id/Idempotency-Key）会跨测试
// 对齐撞号。共享计数器保证同一 RunID 内全进程序号单调唯一（-p=1 串行，跨包不共享进程）。
// 测试套件统一经 NewFactoryForKit 再叠加包级序号偏移，避免 journey/contract 等跨包进程重号。
type Factory struct {
	runID string
	seq   *atomic.Int64
}

var (
	factorySeqMu sync.Mutex
	factorySeqs  = map[string]*atomic.Int64{}
)

func seqForRunID(runID string) *atomic.Int64 {
	factorySeqMu.Lock()
	defer factorySeqMu.Unlock()
	if s, ok := factorySeqs[runID]; ok {
		return s
	}
	s := &atomic.Int64{}
	factorySeqs[runID] = s
	return s
}

// NewFactory 校验 RunID（<=12 字符 [A-Za-z0-9_-]，阶段 3）后构造工厂。
func NewFactory(runID string) (*Factory, error) {
	if !runIDRe.MatchString(runID) {
		return nil, fmt.Errorf("RunID %q 非法：须 1–12 字符 [A-Za-z0-9_-]", runID)
	}
	return &Factory{runID: runID, seq: seqForRunID(runID)}, nil
}

// NewFactoryForKit 在保留完整 RunID 的同时，按测试进程分配独立的序号起点。
// journey/contract 等包在不同 go test 进程中运行时，进程内共享计数无法避免跨包重号；
// 包级偏移让邮箱、工号、消息 ID 与幂等键仍含完整 RunID 且跨包唯一。
// 「不同进程不撞块」是概率性保证（1e6 个块、块长 1e6；k 个进程碰撞概率约 k²/2e6，
// 撞块表现为建员工/邮箱/幂等键的唯一键冲突或超长——响亮失败，不静默通过），
// 且隐含每进程序号消耗 <1e6。
func NewFactoryForKit(kit *Kit) (*Factory, error) {
	if kit == nil || kit.RunID == "" {
		return nil, fmt.Errorf("工厂 Kit/RunID 不能为空")
	}
	if !runIDRe.MatchString(kit.RunID) {
		return nil, fmt.Errorf("RunID %q 非法：须 1–12 字符 [A-Za-z0-9_-]", kit.RunID)
	}
	digest := sha1.Sum([]byte(os.Args[0]))
	// 序号块取哈希的低六位十进制（1e6 个块），块长 1e6：起点 < 1e12（至多 12 位），RunID 取满 12 字符
	// （genRunID / make e2e 默认）时 E2E-<runid>-<seq> 至多 29 字符，留在 users.employee_no VARCHAR(32)
	// （U1）之内。偏移曾取哈希全值 × 1e6（至多 16 位）：12 字符 RunID 下工号达 33 字符，建员工一律 400，
	// 只有哈希 < 1e9 的测试二进制路径碰巧通过。
	offset := int64(binary.BigEndian.Uint32(digest[:4])%1_000_000) * 1_000_000
	key := kit.RunID + "/" + os.Args[0]
	factorySeqMu.Lock()
	seq, ok := factorySeqs[key]
	if !ok {
		seq = new(atomic.Int64)
		seq.Add(offset)
		factorySeqs[key] = seq
	}
	factorySeqMu.Unlock()
	return &Factory{runID: kit.RunID, seq: seq}, nil
}

func (f *Factory) nextSeq() int64 { return f.seq.Add(1) }

// Email 生成 <role>-<runid>-<seq>@e2e.invalid（保留 .invalid TLD，禁真实域名）。
func (f *Factory) Email(role string) string {
	return fmt.Sprintf("%s-%s-%d@e2e.invalid", role, f.runID, f.nextSeq())
}

const passwordLetters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
const passwordDigits = "0123456789"

// Password 生成 16 位含字母+数字的随机口令（U25/GC33：10–128 位）。
// 口令是账号凭据，用 crypto/rand（CSPRNG）取值；其余非凭据的随机项仍用 math/rand/v2。
func (f *Factory) Password() string {
	all := passwordLetters + passwordDigits
	b := make([]byte, 16)
	for i := range b {
		b[i] = all[cryptoIndex(len(all))]
	}
	b[0] = passwordLetters[cryptoIndex(len(passwordLetters))] // 保证含字母
	b[1] = passwordDigits[cryptoIndex(len(passwordDigits))]   // 保证含数字
	return string(b)
}

// cryptoIndex 用 crypto/rand 取 [0, n) 的无偏随机下标（拒绝采样，避免 256 % n 的取模偏差）。
func cryptoIndex(n int) int {
	limit := 256 - 256%n
	for {
		var b [1]byte
		_, _ = crand.Read(b[:])
		if int(b[0]) < limit {
			return int(b[0]) % n
		}
	}
}

// Country 取 ISO 3166-1 白名单随机成员。
func (f *Factory) Country() string { return Countries[rand.IntN(len(Countries))] }

// Region 取 1–9（对应 region_coefficients 种子）。
func (f *Factory) Region() int { return rand.IntN(9) + 1 }

// Language 取 13 语言白名单随机成员。
func (f *Factory) Language() string { return Languages[rand.IntN(len(Languages))] }

// EmployeeNo 生成 E2E-<runid>-<seq>（U1 VARCHAR(32) 上限）。
func (f *Factory) EmployeeNo() string {
	return fmt.Sprintf("E2E-%s-%d", f.runID, f.nextSeq())
}

// idempotencyKeyNamespace 是订单 Idempotency-Key 的 UUIDv5 命名空间（固定值，派生结果可复算）。
var idempotencyKeyNamespace = uuid.NewSHA1(uuid.NameSpaceURL, []byte("ganfanon/e2e/idempotency-key"))

// IdempotencyKey 生成合法 UUIDv5（36 字符，OR16 / orders.idempotency_key VARCHAR(36)）：由 RunID 与工厂
// 序号派生（02 §5.1.5「由 RunID 派生或登记其与 RunID 的映射」），键可反查本轮，不另建映射台账。
func (f *Factory) IdempotencyKey() string {
	return uuid.NewSHA1(idempotencyKeyNamespace, []byte(f.runID+"/"+strconv.FormatInt(f.nextSeq(), 10))).String()
}

// ClientMsgID 生成带 RunID 的会话消息 ID（N28：1–64 字符 [A-Za-z0-9._-]）。
func (f *Factory) ClientMsgID() string {
	return fmt.Sprintf("%s-%d", f.runID, f.nextSeq())
}

// SKU 生成带 RunID 的 SKU 标识。
func (f *Factory) SKU() string { return fmt.Sprintf("SKU-%s-%d", f.runID, f.nextSeq()) }

// MOQ 生成 >=1 的最小起订量（PR1）。
func (f *Factory) MOQ() int { return rand.IntN(100) + 1 }

// Qty 生成 [moq, maxQty] 的下单数量（CR2②）。
func (f *Factory) Qty(moq int) int {
	span := maxQty - moq
	if span > 100000 {
		span = 100000 // 测试数据取合理区间，仍满足上界
	}
	return moq + rand.IntN(span+1)
}

// OrderItems 生成 1–100 行订单明细，每行 moq<=qty<=maxQty（CR2②）。
func (f *Factory) OrderItems() []OrderItem {
	n := rand.IntN(maxOrderItems) + 1
	items := make([]OrderItem, n)
	for i := range items {
		moq := f.MOQ()
		items[i] = OrderItem{SKU: f.SKU(), MOQ: moq, Qty: f.Qty(moq), UnitPrice: f.Amount()}
	}
	return items
}

// QuoteAmount 生成 >0 的报价金额（GC26 十进制规范形，S6）。
func (f *Factory) QuoteAmount() string {
	cents := rand.Int64N(maxCents) + 1
	return formatCents(cents)
}

// QuoteLeadDays 生成 [1,65535] 的报价交期（S6）。
func (f *Factory) QuoteLeadDays() int { return rand.IntN(65535) + 1 }

// Amount 生成 GC26 十进制规范形金额（整数位<=10、无多余前导零、小数<=2、非负）。
func (f *Factory) Amount() string { return formatCents(rand.Int64N(maxCents + 1)) }

// formatCents 以整数分渲染十进制字符串，禁 float64（GC26）。
func formatCents(cents int64) string {
	return fmt.Sprintf("%d.%02d", cents/100, cents%100)
}
