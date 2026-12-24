package transport

import (
	"github.com/sagernet/quic-go/congestion"
	"github.com/sagernet/quic-go/monotime"
	singlogger "github.com/sagernet/sing/common/logger"
	hyCC "github.com/sagernet/sing-quic/hysteria/congestion"
)

// rateCC 是 Xu-One 的自研"定速"拥塞控制（cc: rate，配合 down_mbps/up_mbps 使用）。
//
// 思路与 hysteria 的 brutal 相同：按声明带宽匀速发（pacing），用近 5s 的
// ACK/丢包率微调速率（ackRate 下限 0.8），不因丢包退让——适合高丢包跨境线路。
// 但 hysteria 的公式 cwnd = bps × rtt × 2 / ackRate 是 RTT 成比例的：
// RTT 一旦被排队抬高（实测飙到 3.2s），cwnd 会被正反馈放大到 178MB，
// 接着巨量丢包 → 速率崩塌（brutal@220 实测 18.2→7.9MB/s）。
//
// rateCC 在 brutal 外面加两层护栏：
//  1. cwnd 硬上限 rateCwndCap（4MiB）：RTT 再高 cwnd 也不会超过它，
//     排队有界、可自行排空，不会正反馈雪崩。
//  2. 其余窗口/ pacing 逻辑沿用 brutal（pacing 速率 = bps / ackRate）。
type rateCC struct {
	inner   *hyCC.BrutalSender
	maxCwnd congestion.ByteCount
}

// rateCwndCap 是定速模式下 cwnd 的硬上限。
// 61ms RTT 下 4MiB 窗口对应 ~65MB/s 的带宽时延积，足够覆盖 200-250Mbps 的
// 声明速率而不约束吞吐；同时把 RTT 飙升时的在途量钉死，避免正反馈。
const rateCwndCap = 4 << 20

// NewRateCC 创建定速拥塞控制。mbps 为声明带宽（Mbps）。
func NewRateCC(initialPacketSize congestion.ByteCount, mbps int) congestion.CongestionControlEx {
	bs := hyCC.NewBrutalSender(uint64(mbps)*125000, initialPacketSize, false, singlogger.NOP())
	return &rateCC{inner: bs, maxCwnd: rateCwndCap}
}

func (c *rateCC) window() congestion.ByteCount {
	w := c.inner.GetCongestionWindow()
	if w > c.maxCwnd {
		w = c.maxCwnd
	}
	return w
}

func (c *rateCC) SetRTTStatsProvider(p congestion.RTTStatsProvider) { c.inner.SetRTTStatsProvider(p) }
func (c *rateCC) TimeUntilSend(inFlight congestion.ByteCount) monotime.Time {
	return c.inner.TimeUntilSend(inFlight)
}
func (c *rateCC) HasPacingBudget(now monotime.Time) bool { return c.inner.HasPacingBudget(now) }
func (c *rateCC) OnPacketSent(sentTime monotime.Time, bytesInFlight congestion.ByteCount, pn congestion.PacketNumber, bytes congestion.ByteCount, isRetransmittable bool) {
	c.inner.OnPacketSent(sentTime, bytesInFlight, pn, bytes, isRetransmittable)
}
func (c *rateCC) CanSend(bytesInFlight congestion.ByteCount) bool { return bytesInFlight < c.window() }
func (c *rateCC) MaybeExitSlowStart()                              {}
func (c *rateCC) OnPacketAcked(n congestion.PacketNumber, acked, prior congestion.ByteCount, t monotime.Time) {
	c.inner.OnPacketAcked(n, acked, prior, t)
}
func (c *rateCC) OnCongestionEvent(n congestion.PacketNumber, lost, prior congestion.ByteCount) {
	c.inner.OnCongestionEvent(n, lost, prior)
}
func (c *rateCC) OnRetransmissionTimeout(r bool)     { c.inner.OnRetransmissionTimeout(r) }
func (c *rateCC) SetMaxDatagramSize(s congestion.ByteCount) { c.inner.SetMaxDatagramSize(s) }
func (c *rateCC) InSlowStart() bool                  { return c.inner.InSlowStart() }
func (c *rateCC) InRecovery() bool                   { return c.inner.InRecovery() }
func (c *rateCC) GetCongestionWindow() congestion.ByteCount { return c.window() }
func (c *rateCC) OnCongestionEventEx(priorInFlight congestion.ByteCount, eventTime monotime.Time, acked []congestion.AckedPacketInfo, lost []congestion.LostPacketInfo) {
	c.inner.OnCongestionEventEx(priorInFlight, eventTime, acked, lost)
}
func (c *rateCC) OnPacketNeutered(pn congestion.PacketNumber) { c.inner.OnPacketNeutered(pn) }
func (c *rateCC) OnPacketsLost(leastUnacked congestion.PacketNumber) { c.inner.OnPacketsLost(leastUnacked) }
func (c *rateCC) OnAppLimited(bytesInFlight congestion.ByteCount) { c.inner.OnAppLimited(bytesInFlight) }
