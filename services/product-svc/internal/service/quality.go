package service

// QualitySGS 是 SGS 基准质量标准档：未传 quality_standard 时的缺省值
// （PR4 口径；显式 0 = NONE，不得与「未传」混同）。product / coupon / handler 三处同源引用。
const QualitySGS uint32 = 1
