// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package hub

import (
	"context"
	"crypto/hmac"
	cryptorand "crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/internal/hexstr"
	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/tunnel/mux"
	"github.com/cocomhub/sproxy/pkg/tunnel/xfer"
	_ "github.com/cocomhub/sproxy/pkg/tunnel/xfer/builtin" // 注册内置 TCP 传输层（裸 TCP 中继）
)

// registerFrameTTL 是注册帧等待的超时时间。
const registerFrameTTL = 10 * time.Second

// maxRegisterFrameBytes 是注册帧的最大字节数（防恶意大帧耗尽内存）。
// 注意：conn.Receive 已完整缓冲整条消息后才做此处检查，真实内存上界由传输层
// maxMessageBytes 决定（如 WS 为 1MiB，见 ext/ws/ws.go）；此常量是注册帧专项的
// 收紧阈值（纵深防御），并非内存上界本身（S3）。
const maxRegisterFrameBytes = 64 << 10 // 64 KiB

// 注册 ACK 帧常量（xfer 层一条消息）。导出供 sclient 注册后等待。
// 节点声明 per-node-secret 能力（见 CapabilityPerNodeSecret）时，REG_OK 携带
// 独立 secret，线上格式为 "REG_OK:<base64url secret>"；未声明时为纯 "REG_OK"。
const (
	RegisterAckOK  = "REG_OK"
	RegisterAckErr = "REG_ERR:"
)

// registerAckSecretSep 是 REG_OK 中 secret 字段的分隔符。
const registerAckSecretSep = ":"

// CapabilityPerNodeSecret 是节点声明"希望获得 per-node 独立 secret"的能力标志。
// hub 注册成功后生成 32B 随机 secret 存入 NodeInfo.Secret 并随 REG_OK 下发，
// 供后续批次（B3 服务端校验 / B2 客户端携带）的信令身份校验使用（I1）。
const CapabilityPerNodeSecret = "per-node-secret"

// CapabilityOutboundDial 表示节点可作为中转出口：收到拨号帧时允许向目标地址
// 发起出站 TCP 连接（relay start --dial-allow 时声明）。SmartDial 据此从
// ListHubNodes 中发现「可作多跳中间节点」的候选（fail-closed：无此标记不选）。
const CapabilityOutboundDial = "outbound-dial"

// RegisterFrame 是节点连接后的注册帧（JSON）。
// 向后兼容：若首个流上收到的是非 JSON 裸字符串（旧版仅发 nodeID），
// 则等价于仅携带 NodeID 且无 token 的注册帧。
//
// Capabilities 是节点声明的能力标志列表（可扩展：未来新增能力直接追加
// 字符串常量，hub 端用 hasCapability 判断，旧 hub/旧客户端忽略未知项）。
type RegisterFrame struct {
	NodeID string `json:"node_id"`
	// Token 已废弃：不再用于准入（保留字段避免破坏旧客户端 JSON）。
	Token string `json:"token,omitempty"`
	// AccessKey 是 SproxySig 准入 AccessKey（与凭据 Ring 登记的一致）。
	AccessKey string `json:"access_key,omitempty"`
	// AccessKeyProof 是 ComputeRegisterProof 输出（HMAC-SHA256 证明持有 SK）。
	AccessKeyProof string `json:"access_key_proof,omitempty"`
	// TS / Nonce 是注册证明的防重放字段（M-6）：TS 为 unix 毫秒、Nonce 为一次性随机串，
	// 均参与 ComputeRegisterProof 签名；hub 校验 TS 新鲜度 + nonce 去重。
	TS           int64    `json:"ts,omitempty"`
	Nonce        string   `json:"nonce,omitempty"`
	Meta         Meta     `json:"meta"`
	Capabilities []string `json:"capabilities,omitempty"`
}

// Meta 是节点注册时宣告的附加信息，供 mesh 选路使用。
type Meta struct {
	Addr     string    `json:"addr,omitempty"`     // 节点自身可达地址（直连地址，可为空）
	Services []Service `json:"services,omitempty"` // 本地服务宣告（本地监听或出口可达目标）
	Tags     []string  `json:"tags,omitempty"`     // 可选标签（如 "exit"、"trusted"）
	// RealNodeID 是 mesh 自动对等发现临时注册（disc-<base>-<nano>）代表的本节点真实
	// node-id。hub 强制校验（见 registerNode）：base 必须等于 RealNodeID 且持有该真实
	// 节点 per-node secret 的 HMAC 证明（防冒充他人污染链路池）。
	RealNodeID string `json:"real_node_id,omitempty"`
	// RealNodeProof 是 HMAC-SHA256(真实节点 per-node secret, RealNodeID) 的 hex。
	// 仅 mesh node 的 discovery 临时注册携带；hub 端用存储的真实节点 secret 复核。
	RealNodeProof string `json:"real_node_proof,omitempty"`
}

// Service 描述一个可被 mesh 寻址的服务。
type Service struct {
	Name  string `json:"name"`            // 服务名（mesh connect 的目标）
	Addr  string `json:"addr"`            // 服务地址（127.0.0.1:22、或出口节点可达的 192.x.x.x:22）
	Layer string `json:"layer,omitempty"` // 用途标注（debug/info）
}

// ServicesOf 返回指定节点宣告的服务列表。
func (rt *RouteTable) ServicesOf(id NodeID) []Service {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	if rt.services == nil {
		return nil
	}
	svcs := rt.services[id]
	out := make([]Service, len(svcs))
	copy(out, svcs)
	return out
}

// HasService 返回节点是否宣告了指定名称的服务。
func (rt *RouteTable) HasService(id NodeID, name string) bool {
	_, ok := rt.lookupService(id, name)
	return ok
}

// SetServices 记录节点宣告的服务。
func (rt *RouteTable) SetServices(id NodeID, svcs []Service) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.services == nil {
		rt.services = make(map[NodeID][]Service)
	}
	if len(svcs) == 0 {
		delete(rt.services, id)
		return
	}
	rt.services[id] = svcs
}

// ClearServices 清除节点宣告的服务（节点断开时调用）。
func (rt *RouteTable) ClearServices(id NodeID) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.services != nil {
		delete(rt.services, id)
	}
}

// ServiceHosts 返回宣告了指定服务名的节点 ID 列表。
func (rt *RouteTable) ServiceHosts(name string) []NodeID {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	var out []NodeID
	for id, svcs := range rt.services {
		for _, s := range svcs {
			if s.Name == name {
				out = append(out, id)
				break
			}
		}
	}
	return out
}

// LookupService 返回宣告了指定服务名的节点与其服务地址。
func (rt *RouteTable) LookupService(name string) (NodeID, Service, bool) {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	for id, svcs := range rt.services {
		if _, ok := rt.nodes[id]; !ok {
			continue
		}
		for _, s := range svcs {
			if s.Name == name {
				return id, s, true
			}
		}
	}
	return "", Service{}, false
}

func (rt *RouteTable) lookupService(id NodeID, name string) (Service, bool) {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	for _, s := range rt.services[id] {
		if s.Name == name {
			return s, true
		}
	}
	return Service{}, false
}

// DialRequest 是发往叶子出口节点的导出结构（JSON），
// portal/relay 收到后向 addr 发起出站连接，随后进入字节中转。
type DialRequest struct {
	Dial string `json:"dial,omitempty"` // 目标叶子出站连接的 TCP 地址
	// AwaitResult 请求叶子在出口拨号后回写结果帧（[4B len][DialResultFrame JSON]，I27）。
	// 仅当叶子以 ServeOptions.DialResultFrames 模式运行时响应；旧叶子忽略未知字段
	// （不回帧），调用方按超时处理兼容路径。via-direct 用它确认「X 出口就绪」，
	// 使竞速 Latency 含 X→T 出口段（T2.2 整体链路就绪语义）。
	AwaitResult bool `json:"await_result,omitempty"`

	// E2E 标记数据面为端到端加密字节流（DialE2EStream/ServeE2EStream，与 SK 解耦）：
	// 收到该帧的节点（目标 T 的 relay.Serve 出口拨号路径）执行 ECDH 握手并解密后
	// 再转发到本地服务；中间节点 X（二期 via-node）据此走 ServeE2ERelay 纯字节泵。
	// 旧节点忽略未知字段（按普通 dial 帧处理，明文——本仓版本未发布，无旧端部署）。
	E2E bool `json:"e2e,omitempty"`

	// Path 是出口拨号路径类型（T6 审计）："via-relay"（经 hub 中继到 X）/ "via-direct"
	// （webrtc 直连 X）/ 空（普通直连 mDNS/DialWebRTC）。仅审计日志使用，旧叶子忽略
	// 未知字段（不回帧行为不变），调用方留空 = 普通直连（向后兼容）。
	Path string `json:"path,omitempty"`
}

// UDPRequest 是 UDP 端口映射控制帧（sclient udp map 首帧）：目标叶子的 UDP 目标
// 地址（host:port）。收到后叶子把该流的 mux 作为 UDP 数据报通道（FrameDatagram）。
type UDPRequest struct {
	UDP string `json:"udp,omitempty"` // 目标叶子出站 UDP 地址
}

// DialResultFrame 是叶子出口拨号结果回帧（I27）。
// hub 的 /api/relay/stream 在写 200 前读取 [4B len][DialResultFrame JSON]，
// 据此决定返回 200（ok）或 502/504（error/超时）。
// 仅当叶子以 ServeOptions.DialResultFrames 模式（relay start 经 hub 中继）运行时
// 回写；webrtc 直连（p2p listen）不回写，避免结果帧污染数据流。
type DialResultFrame struct {
	DialResult string `json:"dial_result"`
	Message    string `json:"message,omitempty"`
}

// DialResultFrame 取值。
const (
	DialResultOK    = "ok"
	DialResultError = "error"
)

// NewRegisterFrame 构建注册帧。当无 meta/ak/proof/ts/nonce/caps 时退化为裸 nodeID，
// 保证与旧版 hub（仅接收裸 nodeID）兼容。
// ts/nonce 为注册证明的防重放字段（M-6，与 ComputeRegisterProof 参数一致）。
// caps 为可选变参：声明能力（如 CapabilityPerNodeSecret）后 hub 回 REG_OK 携带
// per-node secret（I1）；现有调用不传 caps 时行为不变。
func NewRegisterFrame(nodeID, ak, proof string, ts int64, nonce string, meta Meta, caps ...string) []byte {
	if meta.Addr == "" && len(meta.Services) == 0 && len(meta.Tags) == 0 && ak == "" && proof == "" && ts == 0 && nonce == "" && len(caps) == 0 {
		return []byte(nodeID)
	}
	frame := RegisterFrame{NodeID: nodeID, AccessKey: ak, AccessKeyProof: proof, TS: ts, Nonce: nonce, Meta: meta, Capabilities: caps}
	b, _ := json.Marshal(frame)
	return b
}

// hasCapability 判断能力列表中是否包含指定能力。
func hasCapability(caps []string, want string) bool {
	return slices.Contains(caps, want)
}

// generateNodeSecret 用 crypto/rand 生成 32 字节随机数并 base64url 编码。
// 该 secret 仅下发到持有该 node_id 注册连接的节点，不落日志。
func generateNodeSecret() (string, error) {
	var b [32]byte
	if _, err := cryptorand.Read(b[:]); err != nil {
		return "", fmt.Errorf("生成 per-node secret 失败: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// buildRegisterAck 构造注册成功 ACK 帧：
//   - secret 为空且不携带 vip → 纯 "REG_OK"（与不感知能力标志的旧客户端兼容）；
//   - includeVIP 且 vip 有效 → "REG_OK:<secret>:<vip>"（secret 空时 "REG_OK::<vip>"）；
//   - 否则 → "REG_OK:<secret>"。
//
// includeVIP 由节点是否声明 CapabilityVirtualIP 门控——旧客户端不声明该能力时
// 收到旧格式，完全向后兼容。
func buildRegisterAck(secret string, vip netip.Addr, includeVIP bool) []byte {
	if includeVIP && vip.IsValid() {
		return []byte(RegisterAckOK + registerAckSecretSep + secret + registerAckSecretSep + vip.String())
	}
	if secret == "" {
		return []byte(RegisterAckOK)
	}
	return []byte(RegisterAckOK + registerAckSecretSep + secret)
}

// maxServiceNameLen / maxServiceAddrLen 是服务宣告字段的长度上限（I3）。
const (
	maxServiceNameLen = 64
	maxServiceAddrLen = 255
)

// containsControlChar 判断字符串是否含控制字符（0x00-0x1F 或 0x7F）。
func containsControlChar(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c == 0x7f {
			return true
		}
	}
	return false
}

// validateServices 校验服务宣告：过滤掉非法条目（空 name/addr、含控制字符、
// 超长），并去除同节点内重复的 name（保留首个）。
// 多节点同名服务保持多候选（不在此做全局去重，不破坏 failover）。
func validateServices(svcs []Service) []Service {
	seen := make(map[string]struct{}, len(svcs))
	out := make([]Service, 0, len(svcs))
	for _, s := range svcs {
		if s.Name == "" || s.Addr == "" {
			continue
		}
		if len(s.Name) > maxServiceNameLen || len(s.Addr) > maxServiceAddrLen {
			continue
		}
		if containsControlChar(s.Name) || containsControlChar(s.Addr) {
			continue
		}
		if _, dup := seen[s.Name]; dup {
			continue
		}
		seen[s.Name] = struct{}{}
		out = append(out, s)
	}
	return out
}

// registerNode 将节点注册到路由表。
// 注意：AddWithInfoAndServices 原子写入节点与服务宣告（重连时清空旧宣告，
// 避免同名节点重连且新注册不带服务时旧服务残留，M4/S4）。
// 节点声明 per-node-secret 能力时生成独立 secret 存入 NodeInfo.Secret（I1/S1）。
//
// mesh 隔离（M-9）：mesh 由注册 AK 解析（accesskey.ParseMesh，原 tunnel.AccessKeyMesh
// 收归 accesskey 后的唯一实现），写入 NodeInfo.Mesh 并
// 注册到该 mesh 的独立 RouteTable（默认 mesh "" 等价单 mesh 行为）。
//
// mesh 自动对等发现临时身份（disc-<base>-<unixnano>）做防冒充校验（S-fix）：
// base 必须等于 Meta.RealNodeID 且持有该真实节点 per-node secret 的 HMAC 证明，
// 否则拒绝注册（fail-closed）。否则任何已准入节点可注册 disc-<victim>-<nano>
// 冒充 victim，污染对端 accept 侧链路池实现 MITM。
func (s *HubServer) buildNodeRegistration(reg *RegisterFrame, m *mux.Mux) (NodeInfo, error) {
	info, err := s.buildNodeIdentity(reg, m)
	if err != nil {
		return NodeInfo{}, err
	}
	if hasCapability(reg.Capabilities, CapabilityPerNodeSecret) {
		// 生成失败（crypto/rand 极端异常）按未声明能力处理，节点仍可注册。
		if secret, err := generateNodeSecret(); err == nil {
			info.Secret = secret
		} else {
			s.logger.Warn("生成 per-node secret 失败，节点按未声明能力处理", "node", reg.NodeID, "error", err)
		}
	}
	mesh := accesskey.ParseMesh(reg.AccessKey)
	s.allocVirtualIP(&info, mesh, reg.NodeID)
	info.Mesh = mesh
	// 保存注册帧声明的能力标志（深拷贝防引用共享：reg.Capabilities 后续可能被调用方复用/修改）。
	info.Capabilities = append([]string(nil), reg.Capabilities...)
	return info, nil
}

// registerNode = 构造身份 + 入表（**不涉及 ACK**）。
//
// 生产路径（handleRegisteredConnection）不用它：那里必须在 ACK 之后才让节点对外可见
// （见该函数的顺序说明）。保留本组合函数是因为它是「注册即入表」的语义单元，
// 被既有单测直接使用。
func (s *HubServer) registerNode(reg *RegisterFrame, m *mux.Mux) (NodeInfo, error) {
	info, err := s.buildNodeRegistration(reg, m)
	if err != nil {
		return NodeInfo{}, err
	}
	s.publishNodeRegistration(reg, info)
	return info, nil
}

// publishNodeRegistration 把节点放进路由表并喂入发现表（DHT）。
//
// 路由表仍是权威，DHT 仅作候选节点来源（供 /api/hub/nodes 合并发现）；
// DHT 失败不阻断连接（只喂入稳定真实节点，见 feedDHT 注释）。
func (s *HubServer) publishNodeRegistration(reg *RegisterFrame, info NodeInfo) {
	mesh := accesskey.ParseMesh(reg.AccessKey)
	s.rt.Add(mesh, info, validateServices(reg.Meta.Services))
	s.feedDHT(mesh, info, reg.NodeID)
}

// buildNodeIdentity 初始化基础 NodeInfo（ID/Mux/Connected/Addr），并对 disc 临时
// 身份做防冒充校验（fail-closed）。校验通过返回填充完的 info；否则返回拒绝错误。
func (s *HubServer) buildNodeIdentity(reg *RegisterFrame, m *mux.Mux) (NodeInfo, error) {
	info := NodeInfo{
		ID:        NodeID(reg.NodeID),
		Mux:       m,
		Connected: time.Now(),
	}
	if reg.Meta.Addr != "" {
		info.Addr = reg.Meta.Addr
	}
	if strings.HasPrefix(reg.NodeID, discPrefix) {
		base, err := s.validateDiscNode(reg)
		if err != nil {
			return NodeInfo{}, err
		}
		info.RealNodeID = base
	}
	return info, nil
}

// validateDiscNode 校验 disc 临时节点身份防冒充（fail-closed）：base 必须等于
// real_node_id 且持有该真实节点 per-node secret 的 HMAC 证明。
func (s *HubServer) validateDiscNode(reg *RegisterFrame) (string, error) {
	base, ok := ParseDiscNodeID(reg.NodeID)
	if !ok || base == "" {
		return "", fmt.Errorf("disc 临时节点 ID 非法: %q", reg.NodeID)
	}
	if reg.Meta.RealNodeID != base {
		return "", fmt.Errorf("disc 临时节点 real_node_id 不匹配（疑似冒充 %q）", base)
	}
	realInfo, ok := s.rt.LookupInfo(NodeID(base))
	if !ok || realInfo.Secret == "" {
		return "", fmt.Errorf("disc 临时节点目标 %q 未注册或未声明 per-node secret", base)
	}
	if !validRealNodeProof(realInfo.Secret, base, reg.Meta.RealNodeProof) {
		return "", fmt.Errorf("disc 临时节点 real_node_id 证明失败（疑似冒充 %q）", base)
	}
	return base, nil
}

// allocVirtualIP 为稳定真实节点分配虚拟 IP（瞬态身份跳过，分配失败仅告警不阻断注册）。
func (s *HubServer) allocVirtualIP(info *NodeInfo, mesh, nodeID string) {
	if isTransientNodeID(nodeID) || s.allocator == nil {
		return
	}
	// 分配失败不阻断注册（虚拟 IP 是增强寻址能力，非注册前提），仅告警——子网
	// 耗尽等极端场景下节点仍可经服务名/--node 寻址。
	if vip, aerr := s.allocator.Alloc(mesh, nodeID); aerr == nil {
		info.VirtualIP = vip
	} else {
		s.logger.Warn("虚拟 IP 分配失败", "node", nodeID, "error", aerr)
	}
}

// feedDHT 把稳定真实节点写入节点发现表（DHT），仅记调试日志不阻断注册。跳过瞬态
// 临时身份（disc-/mesh-/p2p- 拨号临时 ID，拨号后即注销、DHT 无移除路径），否则
// 幽灵节点永久污染发现列表并挤占 k-bucket。
func (s *HubServer) feedDHT(mesh string, info NodeInfo, nodeID string) {
	if s.dht == nil || isTransientNodeID(nodeID) {
		return
	}
	if perr := s.dht.Register(context.Background(), PeerInfo{
		ID:    string(info.ID),
		Addrs: []string{info.Addr},
		Meta:  map[string]string{"mesh": mesh, "addr": info.Addr},
	}); perr != nil {
		s.logger.Debug("DHT 节点注册失败（忽略）", "node", info.ID, "error", perr)
	}
}

// isTransientNodeID 判断 node-id 是否为瞬态临时身份（mesh 自动对等拨号 disc-、
// mesh connect mesh-、p2p p2p- 的 <prefix>-<base>-<16hex> 完整形态）。这些身份拨号
// 完成后即注销，不应喂入 DHT（发现表只保留稳定真实节点）、不应分配虚拟 IP。
//
// S-4：mesh-/p2p- 判断收紧为完整形态（isTransientDialID），避免把以 mesh-/p2p- 开头
// 的合法稳定节点名（如主机名不可解析时 mesh node 回落字面量 "mesh-node"）误判为
// 瞬态身份而不分配虚拟 IP（静默失效）。disc- 保留前缀判断（disc 前缀专用，注册时
// 有 ParseDiscNodeID 严格校验，无稳定节点会用它）。
func isTransientNodeID(nodeID string) bool {
	return strings.HasPrefix(nodeID, discPrefix) || isTransientDialID(nodeID)
}

// isTransientDialID 判断 mesh-/p2p- 拨号临时身份（<prefix>-<base>-<hex 尾段>）。
// 与 AutoRegister 的临时 node-id 格式对齐（fmt.Sprintf("%s-%s-%s", prefix, base,
// newTempSuffix())，newTempSuffix 为 16 位 hex）。尾段须为 hex 且长度符合
// newTempSuffix（8-64 位 hex），base 可含 '-'。
func isTransientDialID(nodeID string) bool {
	for _, prefix := range []string{"mesh-", "p2p-"} {
		if !strings.HasPrefix(nodeID, prefix) {
			continue
		}
		rest := strings.TrimPrefix(nodeID, prefix)
		idx := strings.LastIndex(rest, "-")
		if idx <= 0 {
			return false
		}
		if !hexstr.IsHexRange(rest[idx+1:], 8, 64) {
			return false
		}
		return true
	}
	return false
}

// DiscPrefix 是 mesh 自动对等发现临时节点 ID 的基前缀（不含 '-'，AutoRegister 的
// Prefix 参数用）。完整节点 ID 形如 disc-<base>-<unixnano>，单一来源避免各处硬编码
// 失配（hub 注册校验与 mesh 拨号共用）。
const DiscPrefix = "disc"

// discPrefix 是 mesh discovery 临时节点 ID 的完整前缀（含 '-'）。
const discPrefix = DiscPrefix + "-"

// ParseDiscNodeID 从 mesh discovery 临时节点 ID（disc-<base>-<suffix>）解析真实
// node-id base（base 可含 '-'；suffix 为 16 位随机 hex 尾段，保证并发拨号不碰撞）。
// hub 注册校验与 mesh accept 侧解析共用同一实现，保证"hub 已验证的 base"与
// "accept 侧使用的 base"一致。取最后一个 '-' 之前的全部为 base（base 可含 '-'）；
// 尾段须为合法 hex（对齐 newTempSuffix 格式），避免歧义。
func ParseDiscNodeID(nodeID string) (string, bool) {
	if !strings.HasPrefix(nodeID, discPrefix) {
		return "", false
	}
	rest := strings.TrimPrefix(nodeID, discPrefix)
	idx := strings.LastIndex(rest, "-")
	if idx <= 0 {
		return "", false
	}
	tail := rest[idx+1:]
	if !hexstr.IsHexRange(tail, 8, 64) {
		return "", false
	}
	base := rest[:idx]
	if base == "" {
		return "", false
	}
	return base, true
}

// validRealNodeProof 校验 mesh discovery 临时注册的 real_node_id 证明：
// HMAC-SHA256(secret, realNodeID) 的 hex 与 proof 恒时比较。真实节点的 per-node
// secret 只下发给出该节点（hub 注册时生成、仅 REG_OK 携带），冒充者无法计算证明。
func validRealNodeProof(secret, realNodeID, proof string) bool {
	if secret == "" || proof == "" {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(realNodeID))
	got := hex.EncodeToString(mac.Sum(nil))
	return subtle.ConstantTimeCompare([]byte(got), []byte(proof)) == 1
}

// HubServer 是 Hub 端的节点收口服务：接收 xfer.Conn 连接，
// 完成注册/鉴权并写入 RouteTable；连接断开后自动移除。
//
// 注册协议：节点连接建立后，在 xfer 层（mux 之上）直接发送一条
// 注册消息（JSON 或裸 nodeID），Hub 侧通过 conn.Receive 读取，不占用
// mux 的流创建——这样后续 Tunnel.Serve 的 Open/Accept 与 TCP 流中继
// 可复用同一条 mux 而互不抢 acceptCh。
type HubServer struct {
	rt     *MeshRouteTable
	auth   *Authenticator
	logger *slog.Logger
	// maxConns 是并发连接上限信号量；nil 表示无上限（兼容现有测试构造与极端场景）。
	maxConns chan struct{}
	// dht 是节点发现表（nil = 不启用 DHT 候选，既有行为）。路由表仍 hub 权威；
	// DHT 只作为候选节点来源（注册时喂入，发现时供 /api/hub/nodes 合并）。
	// 由 cmd/sproxy 装配 Kademlia 时经 SetDHT 注入（hub.dht: kad）。
	dht DHT
	// allocator 是虚拟 IP 分配器（默认 NewHubAllocator(DefaultVirtualSubnet)）。
	// 由 cmd/sproxy 装配时经 SetAllocator 注入配置子网对应的分配器（hub.virtual_subnet）。
	// 分配权在 hub：节点不可自选虚拟 IP。
	allocator Allocator
}

// SetDHT 注入节点发现表（DHT）。nil 清除（恢复不启用 DHT 候选）。
// 须在服务器开始处理连接前调用。
func (s *HubServer) SetDHT(dht DHT) {
	s.dht = dht
}

// NewHubServer 创建节点收口服务。auth 为 nil 时视为 fail-closed（拒绝所有注册），
// 防止调用方"遗漏传 auth"走向开放注册（M-7）。
// rt 为每 mesh 独立路由表的聚合（M-9），按注册 AK 解析的 mesh 分表隔离。
// maxConns 为可选变参：传 >0 的值表示 Hub 同时处理的连接数上限（I30），
// 不传或 <=0 表示无上限。
//
// 虚拟 IP：默认创建 hubAllocator（CGNAT 默认子网），registerNode 为稳定节点分配
// 虚拟 IP；显式移除节点（MeshRouteTable.Remove，管理端踢出）时经 SetVIPRelease
// 回调回收。连接断开（RemoveIfOwned）不回收——虚拟 IP 与 node-id 在进程生命周期
// 内稳定绑定，重连复用，彻底消除"断开释放/并发重注册"的重复分配竞态；重启后
// 由快照重建（ReserveSnapshot）只恢复仍持久化的节点，离线节点的地址自然回收。
func NewHubServer(rt *MeshRouteTable, auth *Authenticator, logger *slog.Logger, maxConns ...int) *HubServer {
	if logger == nil {
		logger = slog.Default()
	}
	if auth == nil {
		auth = NewAuthenticator(accesskey.NewRing())
	}
	s := &HubServer{rt: rt, auth: auth, logger: logger, allocator: NewHubAllocator(DefaultHubAllocatorSubnet())}
	s.rt.SetVIPRelease(func(mesh string, id NodeID) {
		// I-1 竞态守卫：Remove 先删节点再触发本回调。若同一 node-id 已被并发重注册
		// 到**同一 mesh**（Add 覆盖旧连接后该 mesh 表内仍有节点），**不释放**——新注册
		// 已复用旧 VIP（assigned 命中），释放会破坏虚拟 IP 唯一性（两个存活节点共享
		// 地址）。
		// 双保险（整体审查发现 2 加固）：
		//   1) LookupInfo 命中且同 mesh 且 VirtualIP 已写回路由表 → 重注册已接管，不释放；
		//   2) HasInMesh（非全局 Has）判断：跨 mesh 移动时旧 mesh 表已移除节点，
		//      HasInMesh 为 false，正确释放旧归属（S-2）。
		// 残余 TOCTOU 窗口（本检查与 Release 之间的重注册，节点未 Add 前路由表查不到）
		// 极小且不引入安全面，由分配器 used 反向映射归属校验兜底；并发交错由
		// TestHubServer_RemoveReRegister_NoDupVIP（分配器侧）与
		// TestHubServer_RemoveReRegister_NoDupVIPInRouteTable（路由表侧）锁定。
		if s.allocator == nil {
			return
		}
		if info, ok := s.rt.LookupInfo(id); ok && info.Mesh == mesh && info.VirtualIP.IsValid() {
			return // 同 mesh 重注册已把 VirtualIP 写回路由表：不释放。
		}
		if s.rt.HasInMesh(mesh, id) {
			return
		}
		s.allocator.Release(mesh, string(id))
	})
	if len(maxConns) > 0 && maxConns[0] > 0 {
		s.maxConns = make(chan struct{}, maxConns[0])
	}
	return s
}

// DefaultHubAllocatorSubnet 返回默认虚拟子网前缀（DefaultVirtualSubnet 的解析结果）。
func DefaultHubAllocatorSubnet() netip.Prefix {
	return netip.MustParsePrefix(DefaultVirtualSubnet)
}

// SetAllocator 替换虚拟 IP 分配器（装配期调用，用配置的 hub.virtual_subnet 构建）。
// nil 清除（恢复不分配虚拟 IP）。与 SetDHT 一致，须在服务器开始处理连接前调用。
func (s *HubServer) SetAllocator(a Allocator) {
	s.allocator = a
}

// Allocator 返回当前虚拟 IP 分配器（供装配期灌回快照重建分配表；nil 表示未启用）。
func (s *HubServer) Allocator() Allocator {
	return s.allocator
}

// TryHandleConn 非阻塞获取一个连接名额；成功时启动 goroutine 调用 HandleConn 处理连接，
// 并在处理结束后释放名额。信号量已满时返回 false，由调用方负责关闭 conn。
// maxConns 未配置（nil）时始终接受，退化为无条件并发处理。
func (s *HubServer) TryHandleConn(ctx context.Context, conn xfer.Conn) bool {
	if s.maxConns != nil {
		select {
		case s.maxConns <- struct{}{}:
		default:
			return false
		}
	}
	go func() {
		if s.maxConns != nil {
			defer func() { <-s.maxConns }()
		}
		_ = s.HandleConn(ctx, conn)
	}()
	return true
}

// ListenTCP 绑定裸 TCP 中继监听地址（同步，绑定错误立即返回，便于装配点 fail-fast）。
// 复用内置 xfer/tcp 传输（长度前缀分帧），连接接入后走与 WS 完全相同的
// HandleConn 注册/鉴权/中继路径——传输层从 ws 扩到 tcp，协议零改动。
func (s *HubServer) ListenTCP(ctx context.Context, addr string) (xfer.Listener, error) {
	tp := xfer.Get("tcp")
	if tp == nil {
		return nil, fmt.Errorf("tcp 传输层未注册")
	}
	ln, err := tp.Listen(ctx, addr)
	if err != nil {
		return nil, fmt.Errorf("hub tcp listen %s: %w", addr, err)
	}
	return ln, nil
}

// AcceptTCP 在已绑定的裸 TCP listener 上接受节点连接，复用 HandleConn 的
// 注册/鉴权/中继（与 WS accept 循环等价，仅传输层不同）。
// 阻塞直到 ctx 取消或 listener 关闭；ctx 取消时返回 nil。
// 连接数上限由 HubServer 信号量（maxConns）控制，超限立即关闭新连接。
func (s *HubServer) AcceptTCP(ctx context.Context, ln xfer.Listener) error {
	for {
		conn, aerr := ln.Accept(ctx)
		if aerr != nil {
			if ctx.Err() != nil {
				return nil
			}
			return aerr
		}
		if !s.TryHandleConn(ctx, conn) {
			s.logger.Warn("Hub TCP 连接数达到上限，拒绝新连接")
			_ = conn.Close()
			continue
		}
	}
}

// HandleConn 接收一个已建立的节点连接，注册并维护其生命周期。
// 阻塞直到连接断开后返回。
//
// 协议顺序（重要）：先读取 xfer 层注册帧（节点连接后发送的一条消息，
// 不经过 mux 流），完成注册/鉴权后再创建 mux 走流协议。
// 若先建 mux，其 readLoop 会与注册帧的 Receive 竞争同一连接。
func (s *HubServer) HandleConn(ctx context.Context, conn xfer.Conn) error {
	// 确保所有退出路径都关闭连接（注册帧读取失败、鉴权失败等
	// 在 mux 创建前 return，不 close 会导致 WS 连接泄漏）。
	defer conn.Close()

	// flushCtx 供 sendRegErr flush 使用（写失败/对端离线时快速放弃，不拖慢连接关闭）。
	flushCtx, flushCancel := context.WithTimeout(context.Background(), 2*time.Second) // NOSONAR: S8239 — 刻意独立超时：连接关闭时仍需 flush 错误帧
	defer flushCancel()

	// sendRegErr 回发错误 ACK（尽力而为，客户端据此判断注册失败）
	sendRegErr := func(reason string) error {
		return s.sendRegisterError(ctx, conn, flushCtx, reason)
	}

	reg, received, err := s.readRegisterFrame(ctx, conn)
	if err != nil {
		if !received {
			// P1-7：注册帧未读到（超时/网络错误）→ 不回 REG_ERR，静默断开让客户端按
			// 网络问题重连。回 REG_ERR 会让客户端 isTerminalRelayError 判终态永久
			// 退出——纯网络抖动即可杀死 relay 守护进程（违反 relay.go 自述契约）。
			s.logger.Warn("读取注册帧失败（网络/超时），静默断开", "error", err)
			return err
		}
		// 已读到帧但非法：回 REG_ERR（客户端据此终止或重试）。
		s.logger.Warn("注册帧非法", "error", err)
		return sendRegErr("bad register frame")
	}
	if reg.NodeID == "" {
		return sendRegErr("missing node_id")
	}
	if s.auth != nil {
		if err := s.authenticateNode(reg); err != nil {
			s.logger.Warn("中继节点鉴权失败", "node", reg.NodeID, "error", err)
			_ = sendRegErr("invalid access key") // 回发 REG_ERR 供客户端终止重连（忽略错误，保留原始鉴权错误）
			return err                           // 保留原始错误（ErrInvalidAccessKey/Proof）供调用方/测试识别
		}
	}
	// reg.AccessKey == "" 时 Authenticate 会因未命中 accessKeys 返回 ErrInvalidAccessKey（fail-closed），
	// 无需额外判断。

	return s.handleRegisteredConnection(ctx, conn, flushCtx, reg, sendRegErr)
}

// authenticateNode 校验注册帧携带的 SproxySig 凭据（凭据 Ring 非空时）。
func (s *HubServer) authenticateNode(reg *RegisterFrame) error {
	return s.auth.Authenticate(reg.AccessKey, reg.AccessKeyProof, reg.NodeID, reg.TS, reg.Nonce)
}

// handleRegisteredConnection 注册帧鉴权通过后，创建 mux、注册节点并维护连接生命周期，
// 阻塞至连接断开（随后由 defer 清理节点）。
func (s *HubServer) handleRegisteredConnection(ctx context.Context, conn xfer.Conn, flushCtx context.Context, reg *RegisterFrame, sendRegErr func(string) error) error {
	m := mux.New(conn, mux.RoleListener)
	defer m.Close()

	info, err := s.buildNodeRegistration(reg, m)
	if err != nil {
		// fail-closed：disc 临时身份防冒充校验失败（或注册表异常）→ REG_ERR 拒绝，
		// 不注册节点。客户端按 REG_ERR 判终态/重试。
		s.logger.Warn("节点注册被拒绝", "node", reg.NodeID, "error", err)
		return sendRegErr(err.Error())
	}
	// **ACK 必须先于「节点入路由表」**（2026-12-09 顺序修正）。
	//
	// 为什么：ACK 走**裸 conn**（`conn.Send`），而 mux 帧走同一个 conn。若先入表再 ACK，
	// 就存在一个窗口——对端已能在路由表里找到本节点并 `mux.Open`（写 FrameOpen），这些
	// 字节会被**本节点的** `awaitRegisterAck` 当成 ACK 读走 ⇒ 注册失败、会话被判损坏
	// （实测日志：`回发注册 ACK 失败 … xfer: connection closed`）。窗口在真机上只有微秒级，
	// 但集成测试稳定命中（先入表后 ACK 的必然结果）。
	//
	// 顺序：Send(ACK) → 入表 → Flush。Flush 放在入表**之后**：它可能阻塞到对端读取
	// （内存管道尤其如此），若放在入表前，读取方已退出时入表永不发生。
	//
	// 节点声明 virtual-ip 能力时 REG_OK 携带本节点虚拟 IP（防 Discover=false 的
	// relay 出口节点 / mesh node 静默失效，无需依赖 discovery 环拉 /api/hub/nodes）。
	ack := buildRegisterAck(info.Secret, info.VirtualIP, hasCapability(reg.Capabilities, CapabilityVirtualIP))
	if ackErr := conn.Send(ctx, ack); ackErr != nil {
		s.logger.Warn("回发注册 ACK 失败", "node", reg.NodeID, "error", ackErr)
		return ackErr
	}

	// ACK 已发出 ⇒ 现在才让节点对外可见（服务宣告同时入表）。
	s.publishNodeRegistration(reg, info)
	s.logger.Info("中继节点已注册", "node", reg.NodeID, "addr", info.Addr)
	// 清理 defer 在入表之后登记：RemoveIfOwned 幂等，未入表时调用无副作用。
	defer s.cleanupNodeOnDisconnect(info, reg.NodeID, m)
	// 与 REG_ERR 对称：关键帧 flush 后再进入 accept 循环，避免 WS 传输下
	// sendLoop 异步写出时连接关闭掐掉排队中的 REG_OK（S24）。
	if fl, ok := conn.(xfer.Flusher); ok {
		if ferr := fl.Flush(flushCtx); ferr != nil {
			s.logger.Debug("flush REG_OK 失败", "node", reg.NodeID, "error", ferr)
		}
	}

	// 阻塞直到连接断开：accept 循环让 mux 保持存活，并消费叶子可能
	// 主动 open 的流（当前协议下叶子只 accept 不 open，正常不会到达）。
	// 循环退出意味着连接断开，随后的 defer 移除节点。
	for {
		stream, aerr := m.Accept(ctx)
		if aerr != nil {
			break
		}
		// 叶子主动开流当前无协议场景，直接关闭（防流堆积在 acceptCh）。
		_ = stream.Close()
	}

	return nil
}

// cleanupNodeOnDisconnect 移除属于本连接的节点（RemoveIfOwned 幂等，仅移除所有权
// 匹配的节点，防 stale identity 误删新连接的同名节点），并同步从发现表（DHT）移除。
// RemoveIfOwned 内部已清除该节点的服务宣告，无需额外 CleanServices。
func (s *HubServer) cleanupNodeOnDisconnect(info NodeInfo, nodeID string, m *mux.Mux) {
	if !s.rt.RemoveIfOwned(info.ID, m) {
		return
	}
	s.logger.Info("中继节点已移除", "node", nodeID)
	// 同步从发现表（DHT）移除，防幽灵节点残留（稳定真实节点断开后不应再出现在
	// /api/hub/nodes 发现列表）。DHT 移除失败不影响连接清理。
	if s.dht != nil && !isTransientNodeID(nodeID) {
		if rerr := s.dht.Remove(context.Background(), string(info.ID)); rerr != nil {
			s.logger.Debug("DHT 节点移除失败（忽略）", "node", info.ID, "error", rerr)
		}
	}
}

// sendRegisterError 尽力回发注册错误 ACK 并返回非 nil error 标识注册失败。
// 关键帧必须经 flush 确保真正写出后再关闭，否则 defer conn.Close() 的
// CloseNow() 会掐掉排队中的 REG_ERR，对端只收到 EOF 而误判网络波动重连。
func (s *HubServer) sendRegisterError(ctx context.Context, conn xfer.Conn, flushCtx context.Context, reason string) error {
	if conn.Send(ctx, []byte(RegisterAckErr+reason)) == nil {
		if fl, ok := conn.(xfer.Flusher); ok {
			if ferr := fl.Flush(flushCtx); ferr != nil {
				s.logger.Debug("flush REG_ERR 失败", "error", ferr)
			}
		}
	}
	return fmt.Errorf("注册失败: %s", reason)
}

// readRegisterFrame 读取节点注册信息。
// 协议：连接建立后，节点在 xfer 层发送一条 JSON 注册帧 {node_id, token, meta}
// （由 hub.NewRegisterFrame 构建；为容错，裸字符串 nodeID 也接受）。
//
// 返回 (reg, received, err)：
//   - received=false：注册帧未读到（超时/网络错误）——调用方不应回发 REG_ERR，
//     静默断开即可（P1-7：瞬时失败回 REG_ERR 会让客户端误判终态永久退出）；
//   - received=true 且 err != nil：已读到帧但非法（过大/缺 node_id）——调用方回 REG_ERR。
//
// 注意：在 xfer 层（conn.Receive）读取，不占用 mux 流的创建。
// 与旧版（base 399ff89）的「mux 控制流发 nodeID」协议不兼容——分支未发布，
// 属协议升级而非破坏。
func (s *HubServer) readRegisterFrame(ctx context.Context, conn xfer.Conn) (*RegisterFrame, bool, error) {
	regCtx, cancel := context.WithTimeout(ctx, registerFrameTTL)
	defer cancel()

	msg, err := conn.Receive(regCtx)
	if err != nil {
		return nil, false, err
	}
	if len(msg) > maxRegisterFrameBytes {
		return nil, true, fmt.Errorf("注册帧过大: %d bytes (max %d)", len(msg), maxRegisterFrameBytes)
	}
	raw := msg

	reg := &RegisterFrame{}
	if err := json.Unmarshal(raw, reg); err != nil {
		// 非 JSON → 裸字符串容错（旧版仅发 nodeID）
		reg = &RegisterFrame{NodeID: strings.TrimSpace(string(raw))}
	} else if reg.NodeID == "" {
		// 合法 JSON 但缺 node_id：拒绝，不把 JSON 垃圾整串当裸串回退（S2）
		return nil, true, fmt.Errorf("注册帧缺少 node_id")
	}
	return reg, true, nil
}
