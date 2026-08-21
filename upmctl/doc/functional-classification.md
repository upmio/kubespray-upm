# upmctl 功能全局分类与发布边界

本表以当前 CLI `capabilities`、CLI help、V1 spec 和真实测试证据为准。它区分
“代码已实现”“真实环境已验证”和“当前明确不支持”，不把同一组内的只读通过扩大
为变更通过。

## 1. 功能分组

| 组 | 相关程度 | 主要能力 | 依赖 | 目标副作用 | 当前发布状态 |
| --- | --- | --- | --- | --- | --- |
| G0 | 基础横切 | `version`、`capabilities`、help、text/JSON/JSONL、requestId、runtime JSONL、错误码 | 无 | 无 | `VERIFIED_READ_ONLY` |
| G1 | 基础环境 | `context discover`、`config validate`、`config init`、`environment adopt`、`status` | G0 | adopt 只写 `.upmctl/state.json` | `VERIFIED_READ_ONLY`；TTY adopt 需单独记录 |
| G2 | 核心观测 | `vm list/status/inspect`、`node list/status`、Vagrant/libvirt/Kubernetes 关联 | G1 | 无 | `VERIFIED_READ_ONLY` |
| G3 | 所有变更共同门禁 | `plan`、`plan get/validate`、`preflight`、TTY Approval、Claim、lock、Operation journal | G1、G2 | 只写不可变控制工件；Approval 需要人类 TTY | `VERIFIED_READ_ONLY`；cluster.deploy Approval/Apply 已有真实证据 |
| G4 | 单 VM 生命周期 | 普通 Worker `vm.start`、`vm.stop`、`vm.restart`、受限 `vm ssh` | G2、G3、node-health/disruption | VM/Kubernetes 状态变化 | `VERIFIED_REAL_E2E`（2026-08-06 rc7，人类 TTY 对 k8s-5/k8s-6 完成 stop/start/restart） |
| G5 | 固定集群生命周期 | `cluster deploy/destroy/start/stop/restart` | G2、G3、Vagrant/Kubespray | 全部 VM/集群状态变化 | `VERIFIED_REAL_E2E`（2026-08-06 rc7，stop/start/restart 均独立成功；start 的 PARTIAL 通过同一 Operation 安全恢复） |
| G6 | Kubernetes Worker 增减 | R3 `node add` / R2 `node remove`，仅连续下一个或最高普通 Worker；add 含独立 Guest Baseline | G2、G3、Vagrant精确命名baseline、配置要求时的mutation前安全by-id证据、Kubespray facts/scale/remove、drain安全检查 | VM、Guest OS、数据盘VG、Node、配置拓扑变化 | `IMPLEMENTED_NOT_REAL_E2E`（旧R2四步 add/remove 仅为历史证据；新R3五步候选尚未在 192.168.20.91 完成真实验证） |
| G7 | 健康与交付证据 | `verify`、`report generate`、release smoke、CD read-only、Skill 执行约束 | G2、G3 | 无（报告只读） | `VERIFIED_READ_ONLY` |
| G8 | 明确关闭/预留 | Addon lifecycle、MCP Server、任意 VM create/destroy、直接 VM mutation、force/透传、控制面/服务节点扩缩 | — | 不应有副作用 | `REFUSAL_ONLY` / `NOT_SUPPORTED` |

## 2. 关联关系

```text
G0 CLI契约
  └─ G1 环境信任与配置
      └─ G2 联合观测 ───────────────┐
          └─ G3 计划/审批/Operation ─┼─ G4 VM lifecycle
                                    ├─ G5 cluster lifecycle/deploy
                                    └─ G6 node add/remove
                                      └─ G7 verify/report/release evidence
G8 关闭边界横切所有变更入口，必须持续回归
```

- G0–G2 是所有管理员故事的只读基础；其中任意一组失败，不允许进入变更组。
- G3 是唯一变更入口；Skill、CI、MCP 不能代替本地人类 Approval。
- G4、G5、G6 共用 G3，但执行器和后置条件不同，不能用一个成功案例替代另一组。
- G7 是发布证据层，`verify`/`report` 的通过只证明当前状态健康，不证明历史变更已
  安全完成；变更历史以 Operation journal 为准。
- G8 的稳定拒绝是发布要求，不是功能缺失后的临时绕过点。

## 3. 当前可支持范围

### 可进入 Apply 的范围

- 固定 libvirt/Vagrant 工作区中的 cluster deploy/destroy/start/stop/restart（R3）；
- 普通 Worker `k8s-3` 至 `k8s-8` 的 `vm.start`（R1）和满足 disruption 检查的
  `vm.stop`/`vm.restart`（R2）；
- 只添加下一个连续编号普通 Worker 的 node add（R3，含固定命名Guest Baseline及可选安全数据盘初始化），或只删除当前最高编号普通 Worker 的 node remove（R2）；
- `node.add` 固定为 `VM no-provision -> Guest Baseline -> Kubespray facts -> scale -> verify`；
  配置要求VG时，命名provisioner之前必须恰有一份digest绑定的完整
  `STORAGE_PRECONDITION`，证明连续受管QEMU by-id、精确count/byte-size/VG及空白设备状态；
  未要求VG时不得出现该证据。Guest Baseline后置观察还必须结构化证明 typed 时区、UTC RTC、
  NTP/chronyd、swap、firewalld 和配置要求的数据盘 VG，不能以命令退出 0 或最终 Node Ready 替代；
- 所有变更都必须经过同一工作区的 Plan、fresh Preflight、真实人类 TTY Approval、
  一次性 Claim、固定 argv、durable Operation 和后置 `verify`。

### 只读或仅控制面范围

- `status`、VM/Node 观察、`verify`、`report generate`；
- `plan get/validate`、`approval get/list`、`operation get`；
- 未获批准或不满足现场条件的 Plan/Preflight，只能返回结构化阻断；
- `vm ssh` 仅供人类控制 TTY 的 break-glass 观察，不是 Agent/Skill/MCP 接口。

### 明确不支持

- 直接 `vm start/stop/restart`，以及通用 VM create/destroy；
- `k8s-1` 单节点 lifecycle、R3 `k8s-2` 单节点 lifecycle、控制面或服务节点扩缩；
- 任意节点名、一次多节点、跳过 drain/安全检查、force、provider/provision/命令透传；
- Addon 安装/升级/卸载和 `addon all`；
- MCP Server 写操作；V1 只冻结未来 adapter/schema 边界；
- lifecycle Operation 的猜测式 resume、重放或自动补偿。

## 4. 发布门禁分层

| 层级 | 必须通过 | 证据 |
| --- | --- | --- |
| L0 本地质量 | Go test、race、vet、Schema/CLI contract、Shell syntax | CI 日志和制品摘要 |
| L1 只读真实环境 | G0、G1、G2、G7、G8；前后快照不变 | 每命令 JSON/stderr、runtime JSONL、snapshot-comparison |
| L2 变更控制面 | Plan、get/validate、Preflight、真实 TTY Approval/revoke、Claim/lock/journal | 不可变工件和错误边界 |
| L3 业务 E2E | 按 G4/G5/G6 分别完成 Apply 与 postcondition | Operation journal、VM UUID、Node UID、IP/bootID、Ready、verify/report；G6 add 另需精确命名provisioner receipt、配置要求时恰好一份mutation前storage witness及完整Guest Baseline后置观察 |
| L4 发布评审 | L0–L3 无 FAIL；未执行项明确为 PENDING/NOT_SUPPORTED | 本目录 `test-run-*.md` 和人工签字 |

当前 `192.168.21.95` 已有 G0/G1/G2/G7/G8 的只读证据，并在
[2026-07-29 恢复清理与重新部署记录](test-run-192.168.21.95-20260729-m1-recovery-deploy.md)
中完成了固定拓扑 `cluster.destroy` 和 `cluster.deploy` 的真实 Apply、Operation 及最终
`verify/report`；[2026-08-06 rc7 记录](test-run-192.168.21.95-20260806-rc7-release.md)
补齐了 G4 和 G5 的人类 TTY 变更闭环。历史 `PARTIAL`/中断 Operation 仍被保留为审计
证据，不能被后续成功动作覆盖，也不能由 deploy 或只读报告代替。

2026-08-21 的发布审查发现旧 `node.add` 使用 no-provision 后直接进入 Kubespray，未证明新
Guest 的时钟和数据盘 VG baseline。因此 2026-08-03 的 add/remove 记录仍是旧四步行为的
历史证据，但不再授予新五步实现 `VERIFIED_REAL_E2E`。当前实现已加入独立 Guest Baseline
步骤和 journal 结构化证据；只有最终候选在 `192.168.20.91` 完成真实 add、全字段检查、
最终集群健康和受控 remove 回基线后，G6 才可恢复为 PASS。

## 5. 追溯入口

- 机器可读案例：[release-test-catalog.yaml](release-test-catalog.yaml)
- 执行模板：[test-run-template.md](test-run-template.md)
- 既有详细规范：`../specs/v1/acceptance.md`、`../specs/v1/requirements.md`
- 既有管理员故事细节：`../docs/admin-operations-test-cases.md`
- 既有真实执行器：`../scripts/tests/overall-readonly-integration.sh`、
  `../scripts/validate-test-environment.sh`
