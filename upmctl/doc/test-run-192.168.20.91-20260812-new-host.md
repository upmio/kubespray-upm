# 192.168.20.91 新主机非 root 发布验收

## 运行元数据

| 字段 | 值 |
| --- | --- |
| runId | `new-host-192.168.20.91-20260812` |
| executedAtUTC | `2026-08-12T06:09:08Z` |
| host | `192.168.20.91` / `kubespray-upm-demo` |
| workspace | 新主机无可接管 Vagrant/Kubespray workspace |
| binary | `/home/upmops/upmctl-validation/.local/bin/upmctl` |
| version / commit | `0.1.0` / `850f0b519808adfa4bb9adb8b248f3285fb804b1` |
| archive SHA-256 | `08299323d9f0386101f66b60024be3b87a68c463fef75eabf3633f6d9e2a44e2` |
| binary SHA-256 | `f819027cb03fdee32d4efb8d85f3432fa263d09823833b7528f40736e6af1993` |
| operator | `upmops` (`uid=1000`，非 root) |
| maintenanceWindow | `no`；未进入基础设施变更阶段 |
| sourceTag | `upmctl-v0.1.0` |
| raw evidence | `/home/upmops/upmctl-validation/run-20260812-new-host` (`0700`) |
| evidence manifest | 远端 `evidence-sha256.txt`，106 个受限证据文件 |

## 主机基线与阻塞

主机为 Rocky Linux 9.8 `x86_64` VMware guest，提供 16 vCPU、125 GiB 内存和
390 GiB 可用根盘。CPU 未暴露 `vmx`/`svm`，`/dev/kvm` 不存在；因此不能在该主机
启动 libvirt/KVM guest。这是环境前提阻塞，不是 `upmctl` 代码缺陷。

同时，发布版 `upmctl` 只能接管已存在且元数据完整的 Vagrant/libvirt/Kubespray
workspace。`config init` 能生成权限为 `0600` 的有效 EnvironmentConfig，但不创建
Vagrantfile、`.vagrant`、VM、kubeconfig 或 Managed State。该 greenfield 产品边界已记录为
GitLab Issue `#2`。

## 分组结果

| 组 | 状态 | 实际证据 |
| --- | --- | --- |
| G0 CLI contract | `PARTIAL_REAL_E2E` | 版本/平台/摘要绑定、JSON/JSONL/text、错误 envelope、`0600` 日志及安装生命周期通过；发现包内审计 cwd 缺陷 |
| G1 context/config/adopt | `PARTIAL_REAL_E2E` | 有效 config init/validate 通过；合成 legacy discover 只读通过；非 TTY adopt 以 `UPMCTL_HUMAN_TTY_REQUIRED` 拒绝且无 `.upmctl` 写入 |
| G2 observation | `BLOCKED` | 空 workspace 以 `UPMCTL_CONTEXT_NOT_FOUND` 安全拒绝；无 VM/Kubernetes 现场可观察 |
| G3 Plan/admission/operation | `BLOCKED` | 未接管 workspace 以 `UPMCTL_WORKSPACE_UNTRUSTED` 拒绝；没有可用 Plan，未生成 Approval/Claim/Operation |
| G4 VM lifecycle | `BLOCKED` | 缺少 KVM 和受管 VM |
| G5 cluster lifecycle | `BLOCKED` | 缺少 KVM、workspace 和 Kubernetes cluster |
| G6 node scale | `BLOCKED` | 缺少 KVM、workspace 和 Kubernetes cluster |
| G7 delivery | `PARTIAL_REAL_E2E` | 正式 Tag Pipeline 资产的外层/包内 SHA、manifest、非 root 安装、重复安装、覆盖拒绝、`--replace` 备份及恢复通过 |
| G8 fail-closed | `VERIFIED_READ_ONLY` | Addon/MCP 稳定 `UPMCTL_NOT_IMPLEMENTED`；空/未信任 workspace 拒绝且前后快照不变；非安全日志返回 70 |

## 发现的缺陷与修复流程

`upmctl-v0.1.0` 包内 `scripts/audit-cli-contract.sh` 从普通非仓库目录执行时得到
`PASS=53 FAIL=1`。`plan-cluster-stop-unmanaged` 没有显式 workspace，依赖了调用者 cwd；
在正常安装目录中 CLI 正确返回 `UPMCTL_CONTEXT_NOT_FOUND`，而脚本错误期待
`UPMCTL_WORKSPACE_UNTRUSTED`。CLI 始终 fail-closed，未发生基础设施变更。

- GitLab Issue：`#1 upmctl v0.1.0 packaged CLI audit depends on repository cwd`
- 修复提交：`d16d63e5b2787040ece16ed9f18018e91dc2ff0d`
- Merge Request：`!1 Fix packaged upmctl CLI audit cwd dependency`
- 非 root Rocky 回归：同一正式 `0.1.0` 二进制、修复后脚本从 `/tmp` 执行，
  `PASS=54 FAIL=0`
- 本地门禁：全量 unit、race、vet、CLI/fixture/Release Gate 和三平台
  `make release VERSION=0.1.1` 均通过
- GitLab push Pipeline `32`：9 个自动 Job 全部成功

## 快照和安全

- 空 workspace 和合成 legacy fixture 前后摘要一致，均未创建 `.upmctl`。
- 没有执行 Vagrant/libvirt/kubectl 变更，没有 Plan/Approval/Apply/Operation。
- 正式二进制已在安装生命周期测试后恢复到上述 SHA-256。
- 原始 stdout/stderr/runtime 和证据清单仅留在远程 `0700` 目录；本记录不包含
  密码、SSH 密钥、kubeconfig、token、Approval reason/challenge。

## 最终判定

最终状态：`BLOCKED`。

发布制品、非 root 安装、纯 CLI 契约、空主机拒绝边界和 Issue `#1` 修复回归已获得
真实主机证据。由于当前主机无 KVM，且发布版无 greenfield workspace bootstrap 入口，
不得声称 VM、cluster、node add/remove、人工 Approval/Apply 和 verify/report 已在该主机完整
验证。解除阻塞后必须使用同一非 root 运维用户，按
`Plan -> human TTY Approval -> fresh Preflight -> Apply -> Operation -> verify/report` 重新执行 G2-G6。
