// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// volumes.go 实现多卷存储的 server 侧装配（任务 3）：把 cfg.Volumes 逐卷打开根 + 建卷容量池
// + ACL 解析为 pkg/volume 纯域类型，并处理 F1 缺省卷根裁决（storage_root 与占位 volumes 的解耦）。
//
// 默认卷 = cfg.Volumes[0]；globalRoot/tenantFor 等既有 handler 语义映射到默认卷根，本任务不把
// 写路径切到卷感知（T4 起），因此单卷零回归可测。
//
// 运行时卷集合（Set 类型 + 其查询/关闭方法）已抽到 pkg/volume/registry；本文件保留配置耦合的
// 装配三函数与消费它的 (h *Handlers) 路由方法。

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/cocomhub/sproxy/internal/slogutil"
	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/server/config"
	serverenclosure "github.com/cocomhub/sproxy/pkg/server/enclosure"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/capacity"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
	"github.com/cocomhub/sproxy/pkg/volume/trusted"
)

// resolveDefaultVolumeRoot 裁决默认卷（Volumes[0]）的物理挂载根（F1 合入门禁）。
//
// 背景：Default()/SetDefaults 在用户未配 volumes 时预合成单默认卷，其 Root 停留在占位
// defaultStorageRoot（"./storage"）。此时若用户显式配置了 storage_root（如 /data），装配按
// Volumes[0].Root 建根会把存储根静默漂移到 ./storage（单卷零回归红线）。
//
// 规则：Volumes[0].Root == defaultStorageRoot（占位形态，即用户未显式给首卷 root）时用
// cfg.StorageRoot 建默认卷根；首卷显式非占位 root 用其本身。第二卷起不经本裁决，直接用各自
// Volumes[i].Root（assembleVolumes 循环内仅 i==0 调用本函数）。
func resolveDefaultVolumeRoot(cfg *Config) string {
	if len(cfg.Volumes) == 0 {
		return cfg.StorageRoot
	}
	if cfg.Volumes[0].Root == defaultStorageRoot {
		return cfg.StorageRoot
	}
	return cfg.Volumes[0].Root
}

// volumeAccum 是卷装配过程的累积状态（各局部卷就地写入；assembleVolumes 循环结束后
// 一次性构造 registry.Set，失败路径经 closeOpenedVolumes 回收已打开卷根）。
type volumeAccum struct {
	roots       map[string]*storage.Root
	external    map[string]registry.ExternalBackend
	storageVols map[string]registry.StorageVolume // U1：统一存储卷身份（本地 localBackend / 外部 Backend）
	pools       map[string]*quota.Pool
	volumes     []volume.Volume
	defaultName string
	// blobResolverSpecs 是「待登记密文解析器」：外部卷装配期先收集（此时 Set 未建），
	// NewSet 之后统一登记（见 RegisterBlobResolverForBackend）。
	blobResolverSpecs []blobResolverSpec
}

// blobResolverSpec 是外部卷的解析器登记意图（target 规格 + 已构造后端）。
type blobResolverSpec struct {
	target string
	be     registry.ExternalBackend
}

// assembleVolumes 按 cfg.Volumes 装配卷集合（V3 通用卷模型）：逐卷按 Type 分派——
//   - 本地卷（Type 空/"local"）：MkdirAll + storage.OpenRoot（LAYOUT_VERSION 校验/写入）+ roots 持有；
//   - 外部卷（其它 Type）：registry.NewBackend（plugin 构造器）→ external 持有（无本地根）。
//
// 所有卷都建容量 Pool + ACL 解析（入账统一）。首卷（默认卷）物理根按 resolveDefaultVolumeRoot
// 裁决（F1，仅本地首卷；外部首卷 → 装配错误 fail-closed——默认卷需要 storage.Root）。
// 任一卷装配失败即整体失败（已打开卷根/外部后端关闭后返回错误，由调用方 fail-fast）。
// cfg 须已归一（Volumes 恒 ≥1，见 Default()/SetDefaults 契约）；空列表视为装配错误（fail-closed）。
//
// 装配产物是 pkg/volume/registry.Set（运行时卷集合）。因 NewSet 收全字段，本函数先在局部累积
// （roots/external/pools/volumes/defaultName 收进 volumeAccum），循环结束后一次性构造；
// 失败路径经 closeOpenedVolumes 回收已打开卷根（构造点之后才有可 Close 的 Set）。
func assembleVolumes(cfg *Config, log *slog.Logger) (*registry.Set, error) {
	log = slogutil.Default(log)
	if len(cfg.Volumes) == 0 {
		return nil, fmt.Errorf("卷集合装配失败：volumes 为空（契约要求 Volumes 恒 ≥1）")
	}
	// **用户面 target 语法翻译**（方案甲）：config 声明 `type: <wrapper>` +
	// `extra.target: "<卷>/<子目录>"` 的嵌套封装卷翻译出装配侧声明词汇（`extra.source`/
	// `extra.wrapper`，内存副本，不改入参 cfg）——卷 **Type 保持不变**（对外身份是 wrapper
	// 类型），随之被 `enclosure.IsDeclared` 判为封装声明 ⇒ 走「推迟装配 + 封印注入 + 配额继承」
	// 的 enclosure 路径。用户面语法与持久化形态都保持不变（store/config 字节零变化）。
	if hasNestedDecl(cfg.Volumes) {
		norm := *cfg
		norm.Volumes = normalizeNestedVolumes(cfg.Volumes)
		cfg = &norm
	}
	acc := &volumeAccum{
		roots:       make(map[string]*storage.Root, len(cfg.Volumes)),
		external:    make(map[string]registry.ExternalBackend, len(cfg.Volumes)),
		storageVols: make(map[string]registry.StorageVolume, len(cfg.Volumes)),
		pools:       make(map[string]*quota.Pool, len(cfg.Volumes)),
		volumes:     make([]volume.Volume, 0, len(cfg.Volumes)),
	}
	for i := range cfg.Volumes {
		if aerr := assembleOneVolume(cfg, log, cfg.Volumes[i], i, acc); aerr != nil {
			closeOpenedVolumes(acc.roots, acc.external)
			return nil, aerr
		}
	}
	// 封装卷：解析声明并向源卷注入封印（源目录禁止直连；无声明时零回归）。
	// 必须在 NewSet 之前——封印相对源卷根命名空间，set 未建时源根已就绪。
	if serr := applyEnclosureSeals(log, acc); serr != nil {
		closeOpenedVolumes(acc.roots, acc.external)
		return nil, serr
	}
	set := registry.NewSet(acc.volumes, acc.roots, acc.external, acc.pools, acc.defaultName)
	// U1：登记统一存储卷身份（本地卷已入 acc.storageVols；外部卷句柄在 NewSet 时已同实例
	// 进入 storageVolumes——RegisterStorageVolume 对已登记重名会报错，故此处只补登本地）。
	if err := registerAccumulatedStorageVolumes(set, acc); err != nil {
		closeOpenedVolumes(acc.roots, acc.external)
		return nil, err
	}
	// 密文↔原始文件解析器（secretdata 等处理层后端实现；其它后端自动跳过）。
	for _, spec := range acc.blobResolverSpecs {
		if set.RegisterBlobResolverForBackend(spec.target, spec.be) {
			log.Info("已登记密文 blob 解析器（按原始文件聚合缓存视图可用）", "target", spec.target)
		}
	}
	return set, nil
}

// assembleOneVolume 装配单卷（按 Type 分派本地/外部）；首卷不得为外部类型（默认卷需本地根）。
func assembleOneVolume(cfg *Config, log *slog.Logger, vc VolumeConfig, i int, acc *volumeAccum) error {
	isExternal := vc.Type != "" && vc.Type != volume.TypeLocal
	if isExternal && i == 0 {
		return fmt.Errorf("默认卷 %q 不能是外部类型 %q（默认卷需要本地 storage.Root）", vc.Name, vc.Type)
	}
	if !isExternal {
		return assembleLocalVolume(cfg, log, vc, i, acc)
	}
	// 外部卷：registry.NewBackend 构造（plugin 分派）；无本地根（roots 不含）。
	return assembleExternalVolume(cfg, log, vc, acc)
}

// registerAccumulatedStorageVolumes 把本地卷统一身份登记进 Set（U1 装配收尾）。
func registerAccumulatedStorageVolumes(set *registry.Set, acc *volumeAccum) error {
	for _, sv := range acc.storageVols {
		if err := set.RegisterStorageVolume(sv); err != nil {
			return err
		}
	}
	return nil
}

// hasNestedDecl 报告卷列表中是否存在「可翻译的用户面嵌套封装声明」（决定是否走翻译副本路径；
// 无则完全零开销、零行为变化）。
func hasNestedDecl(vols []VolumeConfig) bool {
	for _, vc := range vols {
		if _, _, ok := serverenclosure.TranslateNestedDecl(vc.Type, vc.Extra, int64(vc.VolCapacity)); ok {
			return true
		}
	}
	return false
}

// normalizeNestedVolumes 返回翻译后的卷配置副本（不改入参切片/映射；未命中的卷原样保留）。
func normalizeNestedVolumes(vols []VolumeConfig) []VolumeConfig {
	out := make([]VolumeConfig, len(vols))
	copy(out, vols)
	for i := range out {
		typ, extra, ok := serverenclosure.TranslateNestedDecl(out[i].Type, out[i].Extra, int64(out[i].VolCapacity))
		if !ok {
			continue
		}
		out[i].Type = typ
		out[i].Extra = extra
	}
	return out
}

// closeOpenedVolumes 回收装配中途已打开的卷根（失败路径清理）。与原 vs.Close() 在装配失败点上
// **关闭的句柄集合相同**（彼时 tenants 恒空——装配期不建租户，故 Close 实际只关 roots）；差异仅在
// vs.Close() 还删 map 条目、可重复调用，而本函数不删、也不承诺幂等——此处每条失败路径
// 只调一次且紧接 return，无实害。
func closeOpenedVolumes(roots map[string]*storage.Root, external map[string]registry.ExternalBackend) {
	for _, rt := range roots {
		if rt != nil {
			_ = rt.Close()
		}
	}
	for _, be := range external {
		if be != nil {
			_ = be.Close()
		}
	}
}

// buildVolumeFromConfig 把配置层 VolumeConfig 透传为 pkg/volume.Volume 纯域类型（含卷级 retention
// 校验：非默认卷配置 audit_ttl 属误配，Warn + 清零）。
func buildVolumeFromConfig(cfg *Config, log *slog.Logger, vc VolumeConfig, rootDir string) volume.Volume {
	// 卷级 retention（roadmap 11.7-⑨）：透传配置。审计为默认卷单点权威——非默认卷
	// 配置 audit_ttl 属误配，Warn + 清零（禁静默忽略：装配日志可查）。
	ret := volume.Retention{
		VersionTTL: vc.Retention.VersionTTL,
		ShareTTL:   vc.Retention.ShareTTL,
		AuditTTL:   vc.Retention.AuditTTL,
		GCInterval: vc.Retention.GCInterval,
	}
	if ret.AuditTTL > 0 && vc.Name != cfg.Volumes[0].Name {
		log.Warn("卷级 retention：audit_ttl 仅默认卷生效，非默认卷忽略（置零）",
			"volume", vc.Name, "audit_ttl", ret.AuditTTL)
		ret.AuditTTL = 0
	}
	return volume.Volume{
		Name:     vc.Name,
		Type:     vc.Type,
		RootDir:  rootDir,
		Capacity: int64(vc.VolCapacity),
		ACL:      config.ParseVolumeACL(vc.ACL, log),
		Extra:    vc.Extra,
		// 镜像目标（P0 跨卷镜像）：仅本地卷消费（外部卷装配时 MirrorOf 恒空——
		// 外部后端无本地 user 桶可镜像；装配层不在此判断 type，统一透传，
		// 消费方经 MirrorTarget() 过滤外部卷）。
		MirrorOf: vc.MirrorTo,
		Mirrors:  vc.MirrorTargets,
		// 热冷分层（roadmap 3.3 P1）：透传 tier（空 = hot 缺省）。
		Tier: vc.Tier,
		// 明文外部卷 302 直链开关（2026-10-05）：零值 false = 私密默认（服务端转发）。
		DirectLink: vc.DirectLink,
		// 卷级数据保留策略（roadmap 11.7-⑨）：透传（含非默认卷 AuditTTL 清零）。
		Retention: ret,
	}
}

// resolveAssembledRootDir 裁决单个本地卷的装配根：首卷走 resolveDefaultVolumeRoot（F1 合入门禁），
// 非首卷直接用 vc.Root；首卷 root 被裁决覆写时打 Warn 诊断日志。
func resolveAssembledRootDir(cfg *Config, log *slog.Logger, vc VolumeConfig, i int) string {
	rootDir := vc.Root
	if i == 0 {
		rootDir = resolveDefaultVolumeRoot(cfg)
		// F1 诊断日志：首卷 root 为占位 defaultStorageRoot 被裁决覆写为 cfg.StorageRoot 时
		// 打 Warn——「配置写 ./storage、实际落 /data」可诊断（config 层 M-4 保留显式占位值，
		// 装配层视同未配，语义裂口见 resolveDefaultVolumeRoot 注释）。
		if rootDir != vc.Root {
			log.Warn("默认卷根 F1 裁决：Volumes[0].Root 为占位形态，改用 cfg.StorageRoot 建默认卷根",
				"volume", vc.Name, "placeholder_root", vc.Root, "storage_root", cfg.StorageRoot, "resolved_root", rootDir)
		}
	}
	return rootDir
}

// OpenLocalVolumeRoot 打开本地卷根：MkdirAll + storage.OpenRoot（LAYOUT_VERSION 校验/写入）
// + at-rest 加密卷装配（extra.encrypt=true → key 解析 → SetEncryption；cipher 非法 fail-closed）。
// 失败时已关闭本根（由调用方 closeOpenedVolumes 回收其它已开根）。
func OpenLocalVolumeRoot(name, rootDir string, extra map[string]any, log *slog.Logger) (*storage.Root, error) {
	if err := os.MkdirAll(rootDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建卷 %q 根目录失败（%s）: %w", name, rootDir, err)
	}
	rt, err := storage.OpenRoot(rootDir)
	if err != nil {
		return nil, fmt.Errorf("打开卷 %q 根失败（%s）: %w", name, rootDir, err)
	}
	// at-rest 加密卷（roadmap P2 残余）：extra.encrypt=true → key 解析 →
	// rt.SetEncryption 透明加密（key 缺失/长度错 fail-closed，禁静默降级）。
	if vcExtraBool(extra, "encrypt") {
		key, kerr := resolveVolumeEncryptKey(name, extra)
		if kerr != nil {
			_ = rt.Close()
			return nil, fmt.Errorf("加密卷 %q key 解析失败: %w", name, kerr)
		}
		if serr := rt.SetEncryption(key); serr != nil {
			_ = rt.Close()
			return nil, fmt.Errorf("加密卷 %q 装配失败: %w", name, serr)
		}
		// cipher 选型（roadmap P2 加密归档插件化残余）：extra.cipher
		// 算法名 → 分块大小（当前仅 aes-256-gcm 64KiB；未来注册表扩展）。
		if cname := vcExtraStr(extra, "cipher"); cname != "" && cname != "aes-256-gcm" {
			_ = rt.Close()
			return nil, fmt.Errorf("加密卷 %q 未知算法 %q（当前仅 aes-256-gcm）", name, cname)
		}
		log.Info("加密卷装配", "volume", name, "key_file", vcExtraStr(extra, "encrypt_key_file"), "cipher", vcExtraStr(extra, "cipher"))
	}
	return rt, nil
}

// assembleLocalVolume 装配单个本地卷（统一后端 + 容量池 + 卷记录 + 首卷默认名）。
//
// **U1 接线**（docs/archive/2026-10-28-unified-volume-model.md）：改走 `NewLocalBackend`
// 产出统一存储卷身份（`registry.StorageVolume`），不再裸 `OpenLocalVolumeRoot` 只进 roots。
// roots 仍保留（服务默认卷 tenant/globalRoot 存量语义——`localBackend.Root()` 复用同一根），
// storageVols 持有统一身份供 `Set.StorageVolume`/`VolumeView` 取用。
func assembleLocalVolume(cfg *Config, log *slog.Logger, vc VolumeConfig, i int, acc *volumeAccum) error {
	rootDir := resolveAssembledRootDir(cfg, log, vc, i)
	lb, oerr := NewLocalBackend(buildVolumeFromConfig(cfg, log, vc, rootDir), rootDir, log)
	if oerr != nil {
		return oerr
	}
	acc.roots[vc.Name] = lb.Root()
	acc.storageVols[vc.Name] = lb
	acc.pools[vc.Name] = quota.NewPool(int64(vc.VolCapacity))
	acc.volumes = append(acc.volumes, buildVolumeFromConfig(cfg, log, vc, rootDir))
	if i == 0 {
		acc.defaultName = vc.Name
	}
	log.Info("卷装配完成", "volume", vc.Name, "root", rootDir, "capacity", int64(vc.VolCapacity))
	return nil
}

// assembleExternalVolume 装配单个外部卷（registry.NewBackend 构造 + 容量池 + 卷记录），
// 就地写入累积集合；无本地根（roots 不含）。
//
// **推迟装配**（两种情况，判据都是「构造依赖已装配卷集」）：
//   - registry 标记的推迟类型（`IsDeferredType`，如 secretdata：经 secret_url → secrets
//     卷密钥，此时 set 尚未就绪）；
//   - **封装声明卷**（`enclosure.IsDeclared`：**wrapper 类型** + `extra.source`）——后端构造
//     依赖源卷特权视图，由 `enclosure.AttachAll` 在卷集就绪后补装。判据用**声明**而非类型：
//     嵌套封装卷的描述 Type 是其 wrapper 类型（方案甲，见 pkg/volume/enclosure.IsDeclared），
//     按类型分派会误构造（secretdata 的 target 解析对嵌套 target 恒 fail-closed）或漏装配
//     （secrets 非推迟类型）。
//
// 两者都只登记卷元数据（volumes）与容量池（pools）：external 留空，待 RegisterRoutes 卷集合
// 就绪后由装配层逐个构造并挂回（cmd/sproxy storeSecretDataSet + attachSecretdataVolumes /
// enclosure.AttachAll）。
func assembleExternalVolume(cfg *Config, log *slog.Logger, vc VolumeConfig, acc *volumeAccum) error {
	if registry.IsDeferredType(vc.Type) || isEnclosureDecl(vc.Type, vc.Extra) {
		acc.pools[vc.Name] = quota.NewPool(int64(vc.VolCapacity))
		acc.volumes = append(acc.volumes, buildVolumeFromConfig(cfg, log, vc, ""))
		log.Info("外部卷推迟装配（依赖已装配卷集，set 就绪后补装）", "volume", vc.Name, "type", vc.Type, "capacity", int64(vc.VolCapacity))
		return nil
	}
	be, err := registry.NewBackend(context.Background(), buildVolumeFromConfig(cfg, log, vc, ""))
	if err != nil {
		return fmt.Errorf("装配外部卷 %q 失败: %w", vc.Name, err)
	}
	pool := quota.NewPool(int64(vc.VolCapacity))
	acc.pools[vc.Name] = pool
	// 卷级容量记账在 FS 层（capacity.CapacityFS）：凡经 be.FS() 的写路径（上传/转存/
	// 同步 push/备份/服务端 Copy·Move）都被同一卷级计数器拦截，保障所有用户占用之和
	// 不超卷总额度。计数器是**唯一实现**（分片日志账本，跨进程正确 + 重启从已占用起算）；
	// 节点标识与落点由 capacity 内部决定 ⇒ 装配点不可能漏接。
	//
	// **账本落点：节点本地**（用户裁定 2026-10-22）。为什么：卷 FS 上的账本在**每次写前
	// 预留**都要读**全部分片**（含历史进程残留），明文外部卷（baidupcs/webdav/s3）上每次
	// 读 = 一趟远端 API ⇒ 一次上传/转存几十次写 = 数百次远端读，且**任一次读的真错误**
	// （远端抖动/限流）都把整卷置为 degraded ⇒ fail-closed 拒写（实测：2.2GB 转存中途
	// 500 中断）。本地热账本零远端读（写入只追加本地文件，读只扫本地目录）⇒ 远端抖动
	// 不再打断上传/转存；跨实例可见性由**周期归档到卷 FS**（灾备/对账）补。
	// 目录与 secretdata 统一（`<storage_root>/meta/quota/<卷名>`），便于运维与归档策略一致。
	acc.external[vc.Name] = capacity.WrapStorageVolume(vc.Name, be, nil, pool, int64(vc.VolCapacity), 0,
		capacity.WithLedgerDir(volumeLedgerLocalDir(cfg, vc.Name)))
	// 密文↔原始文件解析器登记（secretdata 等处理层后端实现该能力；其它后端自动跳过）。
	// 目标取自卷声明的 extra.target（`<卷名>[/<子路径>]`），决定物理卷与路径前缀。
	if spec, ok := vc.Extra["target"].(string); ok {
		acc.blobResolverSpecs = append(acc.blobResolverSpecs, blobResolverSpec{target: spec, be: be})
	}
	acc.volumes = append(acc.volumes, buildVolumeFromConfig(cfg, log, vc, ""))
	log.Info("外部卷装配完成", "volume", vc.Name, "type", vc.Type, "capacity", int64(vc.VolCapacity),
		"ledger", volumeLedgerLocalDir(cfg, vc.Name))
	return nil
}

// volumeLedgerLocalDir 返回卷容量账本的**节点本地**落点：`<storage_root>/meta/quota/<卷名>`。
// 与 secretdata 的账本落点同形（见 cmd/sproxy/secret_register.go 的 WithLedgerDirIfLocal），
// 使「本地热账本」在全仓只有一个目录约定。
func volumeLedgerLocalDir(cfg *Config, volName string) string {
	return filepath.Join(cfg.StorageRoot, "meta", "quota", volName)
}

// vcExtraBool 读取 vc.Extra 的布尔键（缺省 false）。
func vcExtraBool(extra map[string]any, key string) bool {
	if extra == nil {
		return false
	}
	b, ok := extra[key].(bool)
	return ok && b
}

// volumePrivate 判定卷是否强制服务端读取（A/C 态，2026-10-05 用户裁定反义命名）：
//
//   - secretdata 密文卷恒 true——内容在存储层是密文，必须服务端解密后输出，
//     绝不外出直链（底层是 baidupcs 也一样：服务节点拉密文→解密→明文段转发）。
//   - 明文外部卷 = !v.DirectLink——默认 false（私密，安全默认），显式
//     direct_link: true 才允许下载 302 跳到后端直链（流量不经服务端）。
//   - 本地卷恒走本地服务端路径（无直链概念），返回 true 亦无直链可跳（fail-closed）。
func volumePrivate(v volume.Volume) bool {
	return volumeTypePrivate(v.Type, v.DirectLink)
}

// volumeTypePrivate 是 volumePrivate 的**字段级投影**：装配期装饰决策（如缓存池）
// 只需卷类型与直链开关，无需为一次布尔判定构造完整 volume.Volume。判据保持单一实现。
func volumeTypePrivate(typ string, directLink bool) bool {
	if typ == volume.TypeSecretdata {
		return true
	}
	return !directLink
}

// vcExtraStr 读取 vc.Extra 的字符串键（缺省空）。
func vcExtraStr(extra map[string]any, key string) string {
	if extra == nil {
		return ""
	}
	str, _ := extra[key].(string)
	return str
}

// resolveVolumeEncryptKey 解析加密卷 key：extra.encrypt_key_file（32B raw 或 base64）
// 优先，回落环境变量 SPROXY_VOLUME_ENCRYPT_KEY（base64 32B）。
func resolveVolumeEncryptKey(vol string, extra map[string]any) ([]byte, error) {
	if extra != nil {
		if kf, ok := extra["encrypt_key_file"].(string); ok && kf != "" {
			data, err := os.ReadFile(kf)
			if err != nil {
				return nil, fmt.Errorf("读 key 文件 %s: %w", kf, err)
			}
			return decodeVolumeKey(data)
		}
	}
	if env := os.Getenv("SPROXY_VOLUME_ENCRYPT_KEY"); env != "" {
		return decodeVolumeKey([]byte(env))
	}
	return nil, fmt.Errorf("未提供 key（extra.encrypt_key_file 或 SPROXY_VOLUME_ENCRYPT_KEY）")
}

// decodeVolumeKey 解码 32B key：raw 32B 或 base64（64 字符 → 32B）。
func decodeVolumeKey(data []byte) ([]byte, error) {
	if len(data) == 32 {
		return data, nil
	}
	t := strings.TrimSpace(string(data))
	if b64, err := base64.StdEncoding.DecodeString(t); err == nil && len(b64) == 32 {
		return b64, nil
	}
	return nil, fmt.Errorf("key 必须 32B raw 或 base64（got %d bytes）", len(data))
}

// ---- 写路径卷路由（任务 4）----

// routeErrorKind 区分 routeUpload 失败类别（换卷语义与 HTTP 映射用）。
type routeErrorKind int

const (
	routeErrOther routeErrorKind = iota
	routeErrNotAllowed
	routeErrConflict
	routeErrOwnerFull // owner 全局配额满：不换卷，直接 507
	routeErrVolFull   // 卷容量满：prefer-default 下换下一候选卷
)

// routeError 是 routeUpload 的失败载体：带 HTTP 状态与对外消息。
// kind 供自动路由换卷判断；err 为底层原因（如 quota.ErrStorageFull），errors.Is 可用。
type routeError struct {
	kind   routeErrorKind
	status int
	msg    string
	err    error
}

func (e *routeError) Error() string { return e.msg }
func (e *routeError) Unwrap() error { return e.err }

func newRouteError(kind routeErrorKind, status int, msg string, err error) *routeError {
	return &routeError{kind: kind, status: status, msg: msg, err: err}
}

// volumeRoute 是 routeUpload 的预留结果：目标卷 + 目标卷租户 + owner 全局 Scope 与卷容量池
// 双账本预留句柄。字段经 routeUploadForFiles 交进文件服务域（含 scope——领域侧的
// UploadRoute.Commit 覆盖写差分要用它），成功路径的结算由**领域侧**的
// files.UploadRoute.Commit 完成（写面迁入后本结构不再持有 commit 方法：唯一调用方已迁走，
// 结算规则单一事实源在 pkg/files/service.go），写失败 / 校验失败 / 幂等重复时 release() 双回滚。
type volumeRoute struct {
	volumeName string           // 空 = volSet 未装配（旧路径，无卷语义）
	tenant     *storage.Tenant  // 目标卷上 owner 租户（写盘 root）；外部卷 nil
	sink       files.UploadSink // 外部卷写入源（2026-10-05：普通上传进外部卷；nil = 本地卷）
	scope      *quota.Scope     // owner 全局 Scope（globalPool 未装配时为 nil）
	scopeRes   *quota.Reservation
	pool       *quota.Pool // 目标卷容量池（volSet nil 时为 nil）
	poolRes    *quota.Reservation
}

// release 双回滚（写失败 / checksum 不匹配 / 幂等重复响应）。
func (r *volumeRoute) release() {
	if r.scopeRes != nil {
		r.scopeRes.Release()
	}
	if r.poolRes != nil {
		r.poolRes.Release()
	}
}

// routeUpload 为 owner 的 rel 选目标卷并在 owner 全局 + 卷容量双账本预留（写路径核心）。
// 语义（AD-7/§7，placement/ACL/换卷/显式唯一性/覆盖写 stay-home 全在此）：
//   - 候选 = AllowedVolumes(owner 视图)（ACL allow/deny 已解析进 volume.Volume.ACL）；
//   - 显式 volume（非空）→ 仅该卷候选且须在视图（不在 = 403）；显式先查唯一性（AD-4）：
//     目标卷 stat 已有同 rel → 409；视图其它卷已有同 rel → 409 + 所在卷名；
//   - forceHomeVol（非空）= 已存在 rel 的覆盖写 stay-home（F1-A/F1-B）→ 强制该 home 卷单候选：
//     容量路由只用于新文件，已存在 rel 必须写回其 home 卷；home 卷容量 TryReserve 满直接 507
//     不换卷（与单卷语义一致），防止跨卷双份 + owner 双计。home 卷不在 owner 视图 → 403。
//   - 自动路由（新文件，forceHomeVol 空）：候选按 cfg.Placement（OrderCandidates，used =
//     卷池 Usage 闭包）排序依序尝试：owner 全局 Scope TryReserve 成功 → 卷容量池 TryReserve；
//     卷池满 → Release owner 预留换下一候选；owner 全局满 → 直接 ErrStorageFull 不换卷；
//     全部卷满 → ErrStorageFull。
//
// 返回 volumeRoute（含双预留句柄）。volSet 未装配（旧装配路径）回落既有单卷行为：
// 默认租户 + owner 全局 Scope 预留，无卷容量池（零回归）。forceHomeVol 此时无卷语义
// （唯一根即 home），天然 stay-home。
func (h *Handlers) routeUpload(ctx context.Context, owner, rel, explicitVol string, size int64, forceHomeVol string) (*volumeRoute, error) {
	// 旧装配路径（volSet nil）：单卷零回归——默认租户 + owner 全局 Scope 预留。
	// forceHomeVol 此时无卷语义（唯一根即 home），天然 stay-home。
	if h.volSet == nil {
		return h.routeUploadLegacy(ctx, owner, rel, size)
	}

	owner = normalizeOwner(owner)
	view := volume.AllowedVolumes(h.volSet.All(), owner)
	if len(view) == 0 {
		return nil, newRouteError(routeErrNotAllowed, http.StatusForbidden, msgVolumeNotAllowed, nil)
	}

	// 覆盖写 stay-home（F1-A/F1-B）：rel 已在某卷命中（locateOwnerFile 定位的 home 卷）并走
	// 版本化覆盖写，强制回该 home 卷单候选，容量不足直接 507（reserveVolume 返回
	// routeErrVolFull/routeErrOwnerFull，上传侧映射），不换卷——防止同 rel 跨卷双份 + owner 双计。
	if forceHomeVol != "" {
		return h.routeUploadSingle(ctx, owner, rel, forceHomeVol, size, false, view)
	}

	// 显式指定卷：ACL 校验 + 唯一性查重（AD-4）+ 单候选双预留（无换卷）。唯一性属 HTTP
	// 上传覆盖策略；统一写内核显式卷（S3/DAV/版本恢复）走 RouteTarget（不查重，覆盖写语义）。
	if explicitVol != "" {
		return h.routeUploadSingle(ctx, owner, rel, explicitVol, size, true, view)
	}

	// 自动路由：按 placement 排序候选，依序双预留；owner 全局满不换卷、卷满换下一候选。
	return h.routeUploadAuto(ctx, owner, rel, view, size)
}

// routeUploadAuto 自动路由（新文件，forceHomeVol 空）：按 placement 排序候选依序双预留；
// owner 全局满不换卷、卷满换下一候选。写保护（用户语义 #6）：候选卷该 rel 命中被封装卷
// 占用的子目录 → 跳过该候选（不静默落到占用目录）；全部候选被占用 → 403 直接拒绝。
func (h *Handlers) routeUploadAuto(ctx context.Context, owner, rel string, view []volume.Volume, size int64) (*volumeRoute, error) {
	cfg := h.cfgPtr.Load()
	placement := volume.ModePreferDefault
	if cfg != nil && cfg.Placement != "" {
		placement = volume.Mode(cfg.Placement)
	}
	ordered := volume.OrderCandidates(view, placement, func(name string) int64 {
		if p := h.volSet.Pool(name); p != nil {
			return p.Usage()
		}
		return 0
	})
	var volFullErr error
	for _, v := range ordered {
		route, err := h.reserveVolume(ctx, owner, rel, v.Name, size)
		if err == nil {
			return route, nil
		}
		var re *routeError
		if errors.As(err, &re) && re.kind == routeErrVolFull {
			volFullErr = err // 卷容量满：保留最后一错误，继续下一候选
			continue
		}
		return nil, err // owner 全局满 / 其它：直接返回
	}
	if volFullErr != nil {
		return nil, volFullErr
	}
	return nil, newRouteError(routeErrVolFull, http.StatusInsufficientStorage, msgStorageQuotaExceeded, quota.ErrStorageFull)
}

// routeUploadLegacy 旧装配路径（volSet nil）预留：默认租户 + owner 全局 Scope 预留（单卷零回归）。
// forceHomeVol 此时无卷语义（唯一根即 home），天然 stay-home。
func (h *Handlers) routeUploadLegacy(ctx context.Context, owner, rel string, size int64) (*volumeRoute, error) {
	tnt := h.tenantFor(owner)
	if tnt == nil {
		return nil, newRouteError(routeErrOther, http.StatusBadRequest, errMsgInvalidPath, nil)
	}
	route := &volumeRoute{tenant: tnt, scope: h.quotaScopeFor(owner, rel)}
	if route.scope != nil {
		// **排队等待重试**（独立审核 P2，2026-10-18）：`Scope.WaitReserve` 此前**零生产调用点**
		// ⇒ 用户裁定（2026-10-14）的「严格上界预占 + 不够时**继续队列重试等待**」从未生效，
		// 「真正放得下的文件最终一定成功」落空（一次 507 直接拒）。不足时排队等待释放广播，
		// **超时（默认 30s）后才**按容量不足失败。
		// 残余（如实记录）：未串入请求 ctx（本函数签名无 ctx，需经 files.Runtime 逐层 plumbing）
		// ⇒ 客户端断连时仍等到超时（有界 30s），不影响正确性。
		res, err := route.scope.WaitReserve(ctx, size, h.quotaWaitTimeout)
		if err != nil {
			return nil, newRouteError(routeErrOwnerFull, http.StatusInsufficientStorage, msgStorageQuotaExceeded, err)
		}
		route.scopeRes = res
	}
	return route, nil
}

// routeUploadSingle 单候选卷预留（forceHome 或显式 volume）：视图内校验（不在视图 → 403）
// + 可选唯一性查重（仅显式 volume）+ 单卷双预留。写保护（用户语义 #6）：目标卷该 rel
// 命中被封装卷占用的子目录 → 403（占用目录只读，禁止写）。
func (h *Handlers) routeUploadSingle(ctx context.Context, owner, rel, volName string, size int64, checkUnique bool, view []volume.Volume) (*volumeRoute, error) {
	v, ok := h.volSet.ByName(volName)
	if !ok || !v.Authorize(owner) {
		return nil, newRouteError(routeErrNotAllowed, http.StatusForbidden, msgVolumeNotAllowed, nil)
	}
	if checkUnique {
		if err := h.checkVolumeUniqueness(owner, rel, v.Name, view); err != nil {
			return nil, err
		}
	}
	route, err := h.reserveVolume(ctx, owner, rel, v.Name, size)
	if err != nil {
		return nil, err
	}
	return route, nil
}

// reserveVolume 对单卷做 owner 全局 Scope + 卷容量池双预留。
// owner 全局满 → routeErrOwnerFull（terminal）；卷池满 → routeErrVolFull（调用方可换卷）。
// 卷池预留失败时回滚 owner 全局预留。volSet.Tenant 取卷上租户（默认卷委托 h.tenantFor）。
//
// **外部卷写（2026-10-05 用户裁定：普通上传进外部卷）**：外部卷无 *storage.Tenant
// （volumeTenant → Set.Tenant → Root() nil）。此处放行：Tenant nil 但卷是外部
// （volSet.External 非 nil）→ 装配 externalUploadSink（包装 External FS，key=rel 直接
// 传给后端——外部卷键空间统一 user/<rel>，与读路径 resolveExternalDownload 一致），
// 双账本预留照常（owner 全局 Scope + 卷容量池）。
func (h *Handlers) reserveVolume(ctx context.Context, owner, rel, volName string, size int64) (*volumeRoute, error) {
	// 预占用口径（配额模型 v3）：卷自报**物理上界**优先——secretdata 的 meta pad/parity 与逻辑
	// 大小无关（1KB 文件物理 ≈1–2MB）⇒ 按逻辑预留会在结算（实测）时突破预留。结算按实测收敛，
	// 多预留部分在 Commit 时自动归还。
	size = h.physBoundFor(volName, size)
	tnt := h.volumeTenant(volName, owner)
	external := h.externalSinkFor(owner, volName)
	if (tnt == nil || tnt.Root() == nil) && external == nil {
		return nil, newRouteError(routeErrOther, http.StatusBadRequest, errMsgInvalidPath, nil)
	}
	route := &volumeRoute{volumeName: volName, tenant: tnt, sink: external, scope: h.quotaScopeFor(owner, rel)}
	if route.scope != nil {
		// **排队等待重试**（独立审核 P2，2026-10-18）：`Scope.WaitReserve` 此前**零生产调用点**
		// ⇒ 用户裁定（2026-10-14）的「严格上界预占 + 不够时**继续队列重试等待**」从未生效，
		// 「真正放得下的文件最终一定成功」落空（一次 507 直接拒）。不足时排队等待释放广播，
		// **超时（默认 30s）后才**按容量不足失败。
		// 残余（如实记录）：未串入请求 ctx（本函数签名无 ctx，需经 files.Runtime 逐层 plumbing）
		// ⇒ 客户端断连时仍等到超时（有界 30s），不影响正确性。
		res, err := route.scope.WaitReserve(ctx, size, h.quotaWaitTimeout)
		if err != nil {
			return nil, newRouteError(routeErrOwnerFull, http.StatusInsufficientStorage, msgStorageQuotaExceeded, err)
		}
		route.scopeRes = res
	}
	if err := h.reserveVolumePool(ctx, route, volName, external, rel, size); err != nil {
		return nil, err
	}
	return route, nil
}

// reserveVolumePool 卷级容量池预留（单一出口，卸下 reserveVolume 的认知复杂度）。
// 外部卷只探测**净增**并在成功后立即释放（容量记账权威在 FS 层 CapacityFS）。
func (h *Handlers) reserveVolumePool(ctx context.Context, route *volumeRoute, volName string, external files.UploadSink, rel string, size int64) error {
	pool := h.volSet.Pool(volName)
	if pool == nil {
		return nil
	}
	need := size
	if external != nil {
		need = externalReserveNeed(context.Background(), external, rel, size)
	}
	if need <= 0 {
		return nil // 净增为 0（覆盖写更小/等大）：无需卷池探测
	}
	// R14 C4：**在途预留占满时排队等待**（有界），而非一律立即 507。
	//
	// 语义边界（刻意保守）：只有当容量被**在途预留**（`pool.Reserved() > 0`，即别的写者正在写、
	// 提交/放弃后必然释放）占满时才等待；若满是因为**已提交数据**（`Reserved()==0`），等待没有
	// 任何释放可能 ⇒ 立即 507（避免把「容量确实用完」变成 30s 空等）。
	// 这与 owner Scope 的「始终排队」不同：卷池满通常意味着该换卷/清理，不该盲等。
	res, err := pool.TryReserve(need)
	if err != nil && pool.Reserved() > 0 {
		if wres, werr := pool.WaitReserve(ctx, need, h.quotaWaitTimeout); werr == nil {
			res, err = wres, nil
		}
	}
	if err != nil {
		if route.scopeRes != nil {
			route.scopeRes.Release()
		}
		return newRouteError(routeErrVolFull, http.StatusInsufficientStorage,
			fmt.Sprintf(msgVolumeCapacityExceeded, volName), err)
	}
	if external != nil {
		// 外部卷：卷级容量由 FS 层 CapacityFS 权威记账（本次仅探测用于路由/快速失败，立即释放防
		// 双计）。封装卷同理：其池是 `quota.NewPoolWithParent(源卷池, max_bytes)` 的继承池，
		// 占用由 FS 层计数器提交进自身池后沿父链聚合（阶段 2 迁移移除了旧的「委托子 Scope 例外
		// ——保留 Commit」分支：例外曾为维持父链聚合而存在，而继承池的提交天然聚合）。
		res.Release()
		return nil
	}
	route.pool, route.poolRes = pool, res
	return nil
}

// externalReserveNeed 返回外部卷写入的**净增**字节：容量已按全量记账，覆盖写只需预留
// 增量——否则 `used==capacity` 后该卷一切写入（含把大文件覆盖成小文件）恒 507，只能靠
// 运维删计数文件/重启恢复（第 5 轮对抗评审 P1）。Stat 失败（不存在/后端报错）→ 按全量。
func externalReserveNeed(ctx context.Context, sink files.UploadSink, rel string, size int64) int64 {
	prev, ok, err := sink.Stat(ctx, rel)
	if err != nil || !ok {
		return size
	}
	return max(size-prev, 0)
}

// externalSinkFor 返回外部卷的写入源（External FS 包装为 files.UploadSink）；
// 非外部卷 / 未装配 → nil（本地卷走 Tenant.Root()）。持卷描述（ResolveLocation
// 按共享性自动适配 owner 前缀——评审 M3 + 用户裁定统一入口）。
// 可信卷：外部卷 FS 恒经 trusted.Wrap 包一层（meta 恒生成，skip_verify 只关读侧校验）。
// 写路径自动生成隐藏 .meta（FileMeta 总/分块 sha256+md5），上传/转存目标成为可信卷。
func (h *Handlers) externalSinkFor(owner, volName string) files.UploadSink {
	if h.volSet == nil {
		return nil
	}
	// **仅外部卷**：本函数是「外部卷写入源」；本地卷走 Tenant.Root() 的写内核（原子写/
	// 版本/去重/事件）。`VolumeView` 对本地卷也返回非 nil ⇒ 必须先按 External 判定形态，
	// 否则本地上传会被误判为外部写（不发事件、丢原子写语义）。
	if h.volSet.External(volName) == nil {
		return nil
	}
	// 经**统一取卷入口**（与读路径/转存路径同一装饰链）：写成功后卷状态缓存装饰器会自动
	// 失效（P3：写路径无需知道缓存存在）。此前直取 `External().FS()` ⇒ 上传不失效缓存
	// ⇒ 上传后 list 仍显示旧视图（E2E 捕获）。
	fsys, ok := h.volSet.VolumeView(volName, registry.ViewUser)
	if !ok || fsys == nil {
		return nil
	}
	v, ok := h.volSet.ByName(volName)
	if !ok {
		return nil
	}
	// P1-6 修复：直传外部卷也接本地 staging 配额（与 backup/transfer 统一）——
	// baidupcs StorageFS.WriteFile 先落本地 staging，此前该入口无记账。gate 置于
	// Guard(Wrap) 之外：meta 写经 Wrap.inner（raw）绕过 gate（小字节），主文件写在 gate 预留。
	fsys = h.stagingQuotaFS(owner, fsys)
	return &externalUploadSink{fs: fsys, v: v, owner: normalizeOwner(owner)}
}

// contentLocator 实现 files.VolumeContentLocator：按**内容 sha256** 反查卷内路径。
//
// 为什么要它（2026-11-17 实测）：上传结果/manifest 的 rel 是**快照**，文件事后可能被
// **改名纠正**（`CODE.ext` → `CODE <标题>.ext`）或**目录搬移**（`<桶>/<目录>/…` → `<卷内基准>/<桶>/<目录>/…`）
// ⇒ 调用方用旧 rel 做 Stat 会 `not found`，只能保守拒绝（如"删除本地原件"的重入校验）✗。
//
// 实现：经统一卷视图（与读/写同一装饰链，R27）断言 `LookupByChecksum` 能力；
// 未装配卷集合 / 卷不支持该能力 ⇒ 返回 supported=false（调用方按"不支持"处理，**不得**当成无命中 ✗）。
type contentLocator struct{ h *Handlers }

func (c contentLocator) LocateByChecksum(_ context.Context, volumeName, _ /*owner*/, checksum string) ([]string, bool) {
	if c.h == nil || c.h.volSet == nil || volumeName == "" || checksum == "" {
		return nil, false
	}
	fsys, ok := c.h.volSet.VolumeView(volumeName, registry.ViewUser)
	if !ok || fsys == nil {
		return nil, false
	}
	// 断言可选能力（**不穿透装饰链**：装饰器已按 R21 转发该能力；断言失败即说明漏转发）。
	lk := syncpkg.AssertContentLocator(fsys)
	if lk == nil {
		return nil, false
	}
	return lk.LookupByChecksum(checksum), true
}

// externalVolumeTransferFS 是外部卷**转存/写目标** FS 的解析出口（可信卷语义）：
// 裸后端 FS → trusted.Guard(trusted.Wrap(...))（meta 恒生成 + meta 桶隔离）。
//
// **唯一外部卷写视图出口**——cloud 下载转存（装配层 TransferFSFor / CloudManagerOptions）
// 与统一转存（归档打包后转存外部卷）共用同一 recipe，防「一处可信卷、一处裸卷」的解析
// 漂移（裸卷产物无 sidecar meta、可触达 meta 凭据桶）。
//
// 返回 (fs, scheme, vol, ok)：fs 在裸 FS 未就绪时为 nil；ok=false 表示卷未装配或卷
// 元数据不可解析（调用方按需 fail-closed；scheme 可能为空 = 类型未声明协议）。
func (h *Handlers) externalVolumeTransferFS(volumeName string) (syncpkg.FS, string, volume.Volume, bool) {
	if h.volSet == nil {
		return nil, "", volume.Volume{}, false
	}
	// U2：走统一取卷入口 `VolumeView(name, ViewUser)`（装配期已套 Guard(Wrap) 装饰链）。
	// 本地卷同样返回可信视图（meta sidecar + 桶隔离）——转存目标不再限于外部卷。
	fs, ok := h.volSet.VolumeView(volumeName, registry.ViewUser)
	if !ok || fs == nil {
		return nil, "", volume.Volume{}, false
	}
	vol, vok := h.volSet.ByName(volumeName)
	if !vok {
		// 卷元信息缺失（极罕见装配异常）：仍返回已装饰视图（meta 桶隔离恒生效 + 写面恒
		// 生成 sidecar）——写面也不能触达凭据桶。scheme 未知（无卷描述）。
		return fs, "", volume.Volume{}, false
	}
	return fs, registry.SchemeOf(vol.Type), vol, true
}

// stagingQuotaFS 是外部卷 FS 的**本地 staging 配额统一接线**（用户裁定 2026-10-10：
// 全部外部卷强制本地配额——独立 staging Scope，写前预留/写后释放防本地磁盘打满；
// 不需要 staging 或只占部分空间的卷**显式实现 StagingQuotaExempt** 才豁免；以
// **per-instance** 状态自行接管的卷实现 StagingQuotaCapable（不得是共享单例）。
// 机制化保证：新卷未实现任何接口 → 默认被 StagingQuotaGateFS 强制预留（fail-safe
// 宁多勿漏，不依赖实现者自觉）。
//
// **判据下沉到最内层原始卷**（syncpkg.ApplyStagingQuota）——fs 恒为 trusted 装饰链
// （Guard/Wrap/CapacityFS 都会无条件下回显可选能力接口），直接对 fs 做类型断言会恒真
// 而误判「自管」，使默认 gate 分支永不执行（P0-1）。
// 无 globalPool（未装配配额）→ 直通（零回归）。
func (h *Handlers) stagingQuotaFS(owner string, fs syncpkg.FS) syncpkg.FS {
	return syncpkg.ApplyStagingQuota(fs, h.stagingQuotaTrackerFor(owner))
}

// trustedWrapOpts 装配可信卷装饰器配置（C-MAJOR-4：ChunkSize 从 trusted_volume
// 配置接线——缺省 0 自适应 ChunkSizeForSize；Logger 随装配层注入可观测 meta 失败）。
// TrustedWrapOptions 导出可信卷 Wrap 选项（装配层在 pkg/server 之外装配外部卷写面时
// 复用同一分块/日志口径——如 cmd/sproxy 的 baidupcs 同步载体工厂）。
func (h *Handlers) TrustedWrapOptions() trusted.Options { return h.trustedWrapOpts() }

func (h *Handlers) trustedWrapOpts() trusted.Options {
	opts := trusted.Options{Logger: h.logger}
	if h.cfgPtr == nil {
		return opts // 直接构造的 Handlers（单测/嵌入）无配置指针：缺省零值，nil 安全
	}
	if cfg := h.cfgPtr.Load(); cfg != nil {
		opts.ChunkSize = int64(cfg.TrustedVolume.ChunkSize)
	}
	return opts
}

// warnIfVerifySkipped 在**装配期**对「显式关闭服务端完整性校验」告警一次（M9d，第 7 轮
// MINOR）：`trusted_volume.skip_verify=true` 是可信卷承诺的降级开关（读侧不校验、
// 302 直链前置、外部卷写后不回读），必须启动即可见——此前只有配置注释，运行期无任何提示，
// 运维可能在不知情下长期运行在「无校验」状态。
func warnIfVerifySkipped(cfg *Config, log *slog.Logger) {
	if cfg == nil || log == nil || !cfg.TrustedVolume.SkipVerify {
		return
	}
	log.Warn("trusted_volume.skip_verify=true：服务端完整性校验已**关闭**（可信卷承诺降级）",
		"impact", "下载/转存读侧不校验、外部卷允许 302 直链、外部卷写后不回读交叉校验",
		"hint", "如需恢复默认（校验开启）请置 trusted_volume.skip_verify=false")
}

// verifySkipped 报告是否跳过下载数据校验（trusted_volume.skip_verify；缺省 false =
// 校验开启——默认可信行为）。**只关校验，不关 meta 生成/桶隔离**（meta 恒生成、凭据
// 保护恒生效；skip_verify 仅放宽读侧下载校验，极端性能场景）。
func (h *Handlers) verifySkipped() bool {
	if h.cfgPtr == nil {
		return false
	}
	if cfg := h.cfgPtr.Load(); cfg != nil {
		return cfg.TrustedVolume.SkipVerify
	}
	return false
}

// volumeTenant 返回指定卷上 owner 的租户（写盘 root）。默认卷委托 h.tenantFor（既有
// 默认卷租户缓存（h.tenants，单卷零回归）；非默认卷走 volSet 的按卷缓存（Tenant）。volSet nil / 未知
// 卷名回落默认租户语义（由调用方保证不会走到未知卷名）。
func (h *Handlers) volumeTenant(volName, owner string) *storage.Tenant {
	owner = normalizeOwner(owner)
	if h.volSet == nil || volName == "" || volName == h.volSet.Default().Name {
		return h.tenantFor(owner)
	}
	return h.volSet.Tenant(volName, owner, h.logger)
}

// volumeFileExists 探测指定卷上 owner 的 rel 是否已存在（只读，不创建租户目录）。
// 路径 = <卷根>/<owner>/<rel>（rel 含 user/ 前缀）。
// 语义 fail-closed：卷未知 → (false, nil)；stat 确证不存在（fs.ErrNotExist）→ (false, nil)；
// 其它 stat 错误（权限/IO 等）→ (false, err)，调用方按 500 处理——不得把「探测失败」当
// 「不存在」继续写（防权限/IO 错误下误覆盖判断）。
// localVolumeFileExists 是**仅本地卷**的存在性探针（无本地 root 的外部卷恒 false）。
//
// 与 `volumeFileExists` 的区别：后者对**外部卷**也探测（走 ExternalStat），用于 AD-4
// 唯一性查重；本函数保持「只要本地 root」的语义，供需要 `*storage.Tenant` 的调用点使用
// （archive/export/router wiring —— 它们本来就不支持外部卷）。
func (h *Handlers) localVolumeFileExists(volName, owner, rel string) (bool, error) {
	owner = normalizeOwner(owner)
	rt := h.volSet.Root(volName)
	if rt == nil {
		return false, nil
	}
	_, err := rt.Stat(owner + "/" + rel)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return false, fmt.Errorf("探测卷 %q 文件状态失败: %w", volName, err)
}

func (h *Handlers) volumeFileExists(ctx context.Context, volName, owner, rel string) (bool, error) {
	// **本地卷**：走已有探针（唯一 `Set.Root` 访问点在 localVolumeFileExists，R28 预算不变）。
	if h.volSet.HasLocalRoot(volName) {
		return h.localVolumeFileExists(volName, owner, rel)
	}
	// **外部卷**（s3/secretdata/…）没有本地 *storage.Root（`registry.Set.Root` 只含本地卷）。
	// 旧实现在这里直接 `return false, nil` ⇒ 显式卷唯一性查重（AD-4）对**外部卷恒判"不存在"**
	// ⇒ 同名不同内容的上传永远被放行（静默覆盖）。
	//
	// 实测证据：nightly `TestOverwriteConsistencyRealVolumes/s3` 连续失败
	// （2026-11-28 / 11-29 / 11-30），失败行为
	// `显式卷上同名不同内容的上传应被拒绝（AD-4 卷唯一性查重），实际成功`。
	//
	// 改走与域侧 move/copy 同一事实源（外部卷存在性探测）：未装配接缝 / 未授权 ⇒ 视为不命中
	// （保持零回归）。
	return h.externalVolumeFileExists(ctx, volName, owner, rel)
}

// externalVolumeFileExists 是**外部卷**（无本地 root）的存在性探测，事实源与域侧
// move/copy 的 `volumeHoldsRel` 一致：`ExternalVolumeOps.ExternalStat`（本地卷不会走到这里）。
// 未装配接缝 / 未授权 / 非法路径 ⇒ (false, nil)（不误报冲突）；真探测错误 ⇒ 向上抛
// （调用方按 500 fail-closed，不得把「探测失败」当「不存在」）。
func (h *Handlers) externalVolumeFileExists(ctx context.Context, volName, owner, rel string) (bool, error) {
	// 直接复用装配层同一实现（`externalVolumeOps`，与 `files.WithExternalOps` 注入的是同一个）。
	// **注意键空间**：域侧 rel 形如 `user/<name>`，而 `ExternalStat` 期望**桶内相对路径**
	// （它内部调 `v.ResolveUserLocation(owner, remotePath)` 会自动加 `user/` 段）——
	// 不剥前缀会拼成 `alice/user/user/x` ⇒ 恒判不存在（实测：本仓库 nightly s3 AD-4 失效）。
	ops := externalVolumeOps{h: h}
	return ops.ExternalProbe(ctx, owner, volName, strings.TrimPrefix(rel, "user/"))
}

// checkVolumeUniqueness 显式卷唯一性查重（AD-4）：目标卷已有同 rel → 409；
// 视图其它卷已有同 rel → 409 + 所在卷名。stat 探测失败（非不存在）→ 500 fail-closed。
// 仅在显式 volume 时调用（自动路由唯一性由路由保证）。
func (h *Handlers) checkVolumeUniqueness(owner, rel, targetVol string, view []volume.Volume) error {
	exists, err := h.volumeFileExists(context.Background(), targetVol, owner, rel)
	if err != nil {
		// **后端不可达单独成类（502）**：部署实测（2026-12-03）上传到后端不可达的卷返回
		// `500 保存文件失败` —— 用户/运维都无从判断是「磁盘写坏」还是「网盘/WebDAV 连不上」。
		if files.IsBackendUnreachable(err) {
			return newRouteError(routeErrOther, http.StatusBadGateway,
				"外部存储不可达（卷 "+targetVol+" 连接失败或超时）", err)
		}
		return newRouteError(routeErrOther, http.StatusInternalServerError, errMsgSaveFailed, err)
	}
	if exists {
		return newRouteError(routeErrConflict, http.StatusConflict,
			fmt.Sprintf("目标卷 %q 已存在同名文件", targetVol), nil)
	}
	for _, v := range view {
		if v.Name == targetVol {
			continue
		}
		exists, err := h.volumeFileExists(context.Background(), v.Name, owner, rel)
		if err != nil {
			if files.IsBackendUnreachable(err) {
				return newRouteError(routeErrOther, http.StatusBadGateway,
					"外部存储不可达（卷 "+v.Name+" 连接失败或超时）", err)
			}
			return newRouteError(routeErrOther, http.StatusInternalServerError, errMsgSaveFailed, err)
		}
		if exists {
			return newRouteError(routeErrConflict, http.StatusConflict,
				fmt.Sprintf("同名文件已存在于卷 %q", v.Name), nil)
		}
	}
	return nil
}

// ---- 读路径跨卷定位（任务 5）----

// fileLocation 是一次跨卷定位结果：rel 所在卷名 + 目标卷上 owner 租户（读/删/改盘 root）。
// volumeName 空 = 无卷语义的旧装配路径（volSet nil，唯一根即默认租户）。
type fileLocation struct {
	volumeName string
	tenant     *storage.Tenant
}

// locateOwnerFile 返回 owner 卷视图内 rel（user/ 前缀完整桶路径）所在卷的租户（读定位）：
// 委托**单一实现** pkg/volume.Router.Locate（默认卷快路径 ACL 放行 + stat 命中优先，未命中
// 再按声明序扫描视图其余卷；旧装配路径 volSet nil 视为「唯一默认卷」）。
// 全部未命中返回 (nil, false)。
//
// 唯一性保证（AD-4）下同 rel 不会多卷命中；防御性若真出现多卷命中，Router 取默认卷优先、
// 其余首卷胜出——调用方只应依赖「至多一卷命中」的不变式。
//
// 返回不携带错误：探测失败的卷视同「未命中」（调用方通常回落默认卷根，由 Open/Stat 产出
// 404/500，与单卷既有错误语义一致）。显式指定卷的过滤定位见 locateForRead。
func (h *Handlers) locateOwnerFile(owner, rel string) (*fileLocation, bool) {
	loc, ok := h.volumeRouter().Locate(owner, rel)
	if !ok {
		return nil, false
	}
	// RouterLocation.Volume 空串 = 默认卷（Router 不携带默认卷名，由装配方补回）：
	// fileLocation.volumeName 的既有语义是「默认卷命中时携带默认卷名」。旧装配路径
	// （volSet nil，无卷名）保持空串。
	volName := loc.Volume
	if volName == "" && h.volSet != nil {
		volName = h.volSet.Default().Name
	}
	return &fileLocation{volumeName: volName, tenant: loc.Tenant}, true
}

// volumePoolForTenant 返回 tnt 租户所在卷的容量池（版本桶/恢复等以 tenant 定位写盘但缺卷名
// 上下文的路径补双账本用）。判定：比对租户根物理绝对路径与各卷根 <卷根>/<owner>（卷上租户由
// volumeTenant/tenantFor 恰以该路径 OpenRoot 建立，故 clean 后精确相等）。volSet nil / 租户
// 不可用 / 未命中任何卷 → nil（fail-closed，调用方按无卷语义跳过）。O(n)（n = 卷数，个位数），
// 版本写/删低频路径可接受。
func (h *Handlers) volumePoolForTenant(tnt *storage.Tenant) *quota.Pool {
	if h.volSet == nil || tnt == nil || tnt.Root() == nil {
		return nil
	}
	tenantAbs, ok := tnt.Root().Abs("")
	if !ok {
		return nil
	}
	tenantAbs = filepath.Clean(tenantAbs)
	for _, v := range h.volSet.All() {
		rt := h.volSet.Root(v.Name)
		if rt == nil {
			continue
		}
		volOwnerAbs, ok2 := rt.Abs(tnt.ID)
		if !ok2 {
			continue
		}
		if filepath.Clean(volOwnerAbs) == tenantAbs {
			return h.volSet.Pool(v.Name)
		}
	}
	return nil
}

// defaultVolumeAllows 判断 owner 是否被默认卷 ACL 放行（读/删/改名「未命中回落默认租户」前
// 的护栏——默认卷不在 owner 视图时不得回落默认租户 Open，防经回落读到默认卷自身遗留文件）。
// volSet nil（旧装配路径，无卷 ACL）→ 恒 true（唯一根即默认，零回归）。
//
// 排除面边界（F3/F4/F5 review 成文，不改行为）：本 ACL 门禁覆盖的是 **user 桶文件面**——T6b 触及
// 的六类入口（batch delete/rename、search、share create/access、archive-dir、mkdir、uploadStatus
// 探测）及 download/stat/单删/单改名/版本端点均经本函数/locateOwnerFile 收口，默认卷被排除时
// 这些入口对默认卷 user 桶遗留一律不可见。以下为**设计内例外**（服务端自有桶/聚合面，不属 user
// 文件门禁范围，§6「meta 单点权威 + 默认卷为元数据面」/§11「cloud/archive 产物落默认卷」）：
//   - /api/stats 聚合（statsRootFor）：仍聚合默认卷 owner 根的**总量文件数/字节**（无文件名/内容）；
//   - sync pull 目标（syncTenantRoot）：按 owner 解析默认卷 user 根，pull 产物写默认卷 user 桶；
//   - cloud-archive 源/输出（cloud_archive_handler）：cloud 桶与 archive 桶均默认卷，owner 可经
//     自建归档回读默认卷上自己生成的内容。
//
// 若未来把「排除」理解为撤销 owner 对默认卷一切内容访问，需另行调整上述聚合/服务端桶例外。
func (h *Handlers) defaultVolumeAllows(owner string) bool {
	// 未装配（旧装配路径，无卷语义）⇒ 恒 true（唯一根即默认）。
	// **必须在这里判具体指针**：`h.volSet` 是 nil 指针时传入接口参数会变成
	// **typed-nil 非 nil 接口**（AGENTS.md 的 typed-nil 陷阱）⇒ 下游方法在 nil 接收者上 panic。
	if h.volSet == nil {
		return true
	}
	// 判据唯一实现在 pkg/volume（与 pkg/files 同一函数，2026-12-05 收敛）。
	return volume.DefaultVolumeAllows(h.volSet, normalizeOwner(owner))
}

// 注：primaryViewTenant 已于文件服务抽取时下沉 pkg/files（领域内纯策略：只依赖
// volume.AllowedVolumes(pkg/volume，G0) 与接缝里的 VolSet/VolumeTenant/TenantFor，
// 无任何 Handlers 私有状态），见 pkg/files/dirs.go。—— pkg/server 内已无消费者。

// locateForRead 是读/删/改名路径的卷定位统一入口（带可选显式 volume 过滤）：
//   - explicitVol 非空 → 只在指定卷定位；未知卷名或 owner 不在该卷视图（ACL）→ 未命中
//     （fail-closed，调用方按 404，不泄卷存在性）；
//   - explicitVol 空 → 全视图定位（locateOwnerFile）。
//
// locateForRead 用**本地卷**探测（该调用点需要 `storage.Tenant`；外部卷无租户 ⇒ 恒未命中）。
func (h *Handlers) locateForRead(owner, rel, explicitVol string) (*fileLocation, bool) {
	owner = normalizeOwner(owner)
	if explicitVol != "" {
		if h.volSet == nil {
			return nil, false
		}
		v, ok := h.volSet.ByName(explicitVol)
		if !ok || !v.Authorize(owner) {
			return nil, false
		}
		exists, err := h.localVolumeFileExists(v.Name, owner, rel)
		if err != nil || !exists {
			return nil, false
		}
		tnt := h.volumeTenant(v.Name, owner)
		if tnt == nil {
			return nil, false
		}
		return &fileLocation{volumeName: v.Name, tenant: tnt}, true
	}
	return h.locateOwnerFile(owner, rel)
}
