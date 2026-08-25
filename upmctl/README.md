# upmctl

`upmctl` 是 Kubespray UPM 的 Go 管理 CLI。当前 M1 交付包含受管 libvirt 环境接管、配置初始化/校验、VM 与 Kubernetes 节点只读观察、固定拓扑集群生命周期、尾部 Worker 增减、普通 Worker 生命周期、验证与报告，以及基于 Plan/Approval/Preflight/Operation 的受控执行闭环。所有变更仍只通过固定的 Vagrant、Kubespray 和 kubectl 执行器，不能透传任意参数；`vm.stop`/`vm.restart` 仅允许普通 Worker `k8s-3..k8s-8`，其 lifecycle Operation 不支持 resume；固定 `cluster.start/stop/restart` 支持基于 durable step receipt 的只读观察和按首个未证明步骤继续，未知回执、身份/拓扑漂移或不安全观察均 fail-closed。声明式配置命令不创建 workspace、VM 或集群，也不调用外部工具；Addon 和 MCP 仍是明确预留能力。cancel 只阻止尚无 `STEP_RUNNING` 的 Operation，不发送信号或回滚目标环境。

规范入口：[specs/v1/README.md](specs/v1/README.md)。

发布前功能分组、完整测试案例和真实环境判定基准统一维护在
[doc/README.md](doc/README.md)。`docs/` 中的手册和历史报告是辅助阅读材料，
发布评审以 `doc/release-test-catalog.yaml` 及对应 `test-run-*.md` 为准。

## 当前可用命令

```bash
go run ./cmd/upmctl help
go run ./cmd/upmctl --help
go run ./cmd/upmctl help environment
go run ./cmd/upmctl help config
go run ./cmd/upmctl help vm
go run ./cmd/upmctl help plan
go run ./cmd/upmctl help approval
go run ./cmd/upmctl help apply
go run ./cmd/upmctl help operation
go run ./cmd/upmctl version
go run ./cmd/upmctl capabilities --output json
go run ./cmd/upmctl environment adopt --environment-id env-lab-01 --workspace /path/to/legacy/deployment/workspace
go run ./cmd/upmctl context discover --output json
go run ./cmd/upmctl config init --file /path/to/environment.json --from /path/to/environment-source.yaml --non-interactive --output json
go run ./cmd/upmctl config validate --file /path/to/environment.json --output json
go run ./cmd/upmctl config validate --workspace /path/to/deployment/workspace
go run ./cmd/upmctl status --workspace /path/to/deployment/workspace
go run ./cmd/upmctl vm list --workspace /path/to/deployment/workspace
go run ./cmd/upmctl vm status k8s-1 --workspace /path/to/deployment/workspace
go run ./cmd/upmctl vm inspect k8s-1 --output json --workspace /path/to/deployment/workspace
go run ./cmd/upmctl vm ssh k8s-1 --workspace /path/to/deployment/workspace
go run ./cmd/upmctl node list --output json --workspace /path/to/deployment/workspace
go run ./cmd/upmctl node status k8s-1 --output json --workspace /path/to/deployment/workspace
go run ./cmd/upmctl plan vm start --node k8s-3 --output json --workspace /path/to/deployment/workspace
go run ./cmd/upmctl plan vm stop --node k8s-3 --output json --workspace /path/to/deployment/workspace
go run ./cmd/upmctl plan vm restart --node k8s-3 --output json --workspace /path/to/deployment/workspace
go run ./cmd/upmctl plan cluster deploy --output json --workspace /path/to/deployment/workspace
go run ./cmd/upmctl plan cluster destroy --output json --workspace /path/to/deployment/workspace
go run ./cmd/upmctl plan cluster start --output json --workspace /path/to/deployment/workspace
go run ./cmd/upmctl plan cluster stop --output json --workspace /path/to/deployment/workspace
go run ./cmd/upmctl plan cluster restart --output json --workspace /path/to/deployment/workspace
go run ./cmd/upmctl plan node add --output json --workspace /path/to/deployment/workspace
go run ./cmd/upmctl plan node remove --output json --workspace /path/to/deployment/workspace
go run ./cmd/upmctl plan node recover-add --operation-id operation-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef --output json --workspace /path/to/deployment/workspace
go run ./cmd/upmctl plan node recover-remove --operation-id operation-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef --output json --workspace /path/to/deployment/workspace
go run ./cmd/upmctl plan get plan-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef --output json --workspace /path/to/deployment/workspace
go run ./cmd/upmctl plan validate plan-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef --output json --workspace /path/to/deployment/workspace
go run ./cmd/upmctl preflight --plan-id plan-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef --output json --workspace /path/to/deployment/workspace
go run ./cmd/upmctl approval grant --plan-id plan-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef --workspace /path/to/deployment/workspace
# 仅测试候选制品：必须同时满足测试构建、环境授权和私有审计日志要求
UPMCTL_TEST_AUTO_APPROVAL=1 UPMCTL_TEST_ENVIRONMENT_ID=env-test \
  ./bin/upmctl-linux-amd64-test approval grant --test-auto \
  --plan-id plan-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef \
  --workspace /path/to/deployment/workspace --output json \
  --request-id ci-approval-001 --log-file /var/log/upmctl/runtime.jsonl
go run ./cmd/upmctl approval get approval-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef --output json --workspace /path/to/deployment/workspace
go run ./cmd/upmctl approval list --output json --workspace /path/to/deployment/workspace
go run ./cmd/upmctl approval revoke approval-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef --workspace /path/to/deployment/workspace
go run ./cmd/upmctl apply --plan-id plan-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef --workspace /path/to/deployment/workspace
go run ./cmd/upmctl operation get operation-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef --workspace /path/to/deployment/workspace
go run ./cmd/upmctl operation cancel operation-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef --workspace /path/to/deployment/workspace
go run ./cmd/upmctl operation resume operation-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef --workspace /path/to/deployment/workspace
go run ./cmd/upmctl verify --output json --workspace /path/to/deployment/workspace
go run ./cmd/upmctl report generate --output json --workspace /path/to/deployment/workspace
```

帮助命令是离线、稳定的纯文本入口，不发现工作区，不调用Vagrant、virsh或kubectl，也不创建`.upmctl`状态。帮助始终输出文本，即使指定`--output json`；默认不写日志，只有显式传入`--log-file`时才记录最小化的CLI生命周期事件。`help approval`说明本地人类控制TTY边界，`help apply`和`help operation`说明固定执行、取消与恢复边界。

VM外部观察只会对`.upmctl/state.json`中绑定了Vagrantfile、config.rb和kubeconfig摘要的Managed Environment执行。Legacy或损坏工作区可以运行被动`config validate/status`，但不会加载其中的Ruby、Vagrantfile或kubeconfig。

`environment adopt`用于安全接管已有的legacy libvirt Vagrant工作区。它必须由工程师直接在本地控制TTY执行：CLI会展示workspace、绑定文件摘要和所有机器UUID，并从TTY读取reason及随机挑战。该命令拒绝Skill/MCP/pipe/CI、parallels或混合provider、未知/缺失节点、非法/重复UUID、symlink、不安全config和任何已有`.upmctl`状态。成功时仅原子创建权限为`0700/0600`的`.upmctl/state.json`，记录OS actor、人机证据、request ID和CLI版本；不会运行Vagrant、virsh、kubectl或修改目标环境。OS/TTY记录是审计线索，不是现实身份的强认证。

Adopt不会从legacy `config.rb`静默生成声明式配置。接管完成后，管理员必须单独评审一份与
`config.rb`完全一致的`EnvironmentConfig`，先执行`config validate --file SOURCE`，再用
`config init --file TARGET --from SOURCE --non-interactive`发布到固定目标
`$WORKSPACE/.upmctl/environment-config.json`。规范化目标权限为`0600`。若legacy配置启用了代理，typed配置必须使用
`localFile` secret reference，不得内联代理值。缺少该文件时，mutation Plan会固定返回
`UPMCTL_ENVIRONMENT_CONFIG_REQUIRED`；不一致时返回`UPMCTL_ENVIRONMENT_CONFIG_MISMATCH`。

`plan vm start|stop|restart` 都先生成审计结果：

- `NOOP`：VM已经满足start目标，不写Plan文件。
- `BLOCKED`：安全条件不满足，不写Plan文件。
- `ACTION_REQUIRED`：在 `<workspace>/.upmctl/plans/` 原子保存30分钟有效的不可变Plan。

三种结果都包含 `planId` 和 `planDigest`。普通Worker start为R1，`k8s-1`/`k8s-2` start为R2；普通Worker stop/restart、tail-worker node remove和node recovery为R2；包含Guest Baseline和可选数据盘初始化的tail-worker node add，以及固定cluster deploy/start/stop/restart/destroy为R3。写入 `.upmctl/plans/` 只是 `upmctl` 控制面状态，不会执行Vagrant、virsh、kubectl或SSH变更命令。固定workflow只有在fresh Preflight通过且经本机人类TTY Approval后才能进入Apply；`k8s-1`始终拒绝单节点lifecycle，`k8s-2`仍是只读单节点Plan-only范围。

`plan get`安全读取并校验持久化Plan；`plan validate`只校验Plan工件、TTL及Environment、Config和Managed State绑定，不重新观察现场。`preflight --plan-id`会重新运行既有只读观察并比较Plan中的三个basis摘要。三个命令都不写文件。

未批准或发生漂移的Plan会返回阻断结果。只有已批准的受支持Plan才可能在fresh Preflight后返回READY：普通Worker R1 `vm.start`、普通Worker`k8s-3..k8s-8`的R2 `vm.stop`/`vm.restart`、固定R3 cluster workflow、连续尾Worker R3 node add、R2 node remove，以及满足终态失败证据约束的R2 node recovery workflow。

```text
preflightStatus=PASSED
applyDecision=READY
executionAvailable=true
approvalStatus=APPROVED
```

正常的`approval grant/revoke`只能由人类直接在本地控制TTY运行。grant只接受`--plan-id`，revoke只接受`APPROVAL_ID`；reason与typed challenge从控制TTY读取，UID、用户名、主机名和终端由OS观察，不接受subject/reason/actor参数。记录的OS和TTY证据用于审计，不代表独立强身份认证。可获批范围是普通Worker R1 `vm.start`、普通Worker`k8s-3..k8s-8`的R2 `vm.stop`/`vm.restart`、固定R3 cluster workflow、连续尾Worker R3 node add、R2 node remove和满足终态证据约束的R2 node recovery workflow；每个Plan最多一个Approval，有效期为10分钟且不超过Plan过期时间。

开发/测试流水线可使用显式隔离的自动批准路径，但不能伪造人类TTY：只有用`-tags upmctl_test`构建的测试候选制品，且同时设置`UPMCTL_TEST_AUTO_APPROVAL=1`、`UPMCTL_TEST_ENVIRONMENT_ID=<精确环境ID>`，并传入`--test-auto --log-file PATH`时才允许执行。该路径生成`test-auto-approval-v1`、`test-automation`、`non-interactive-test`和`automated-audit`标签，仍执行完整fresh Preflight、Plan绑定、单次原子发布和Approval TTL；正常发布构建或环境ID不匹配时固定拒绝。测试候选制品不得部署到生产环境。

Approval保存在`.upmctl/approvals/by-plan/<planId>.json`；撤销记录或单次Plan Claim保存在`.upmctl/admissions/<planId>.json`。撤销与开始执行不能并发成功；受支持的Apply会在环境锁内持久化Claim和Operation journal。`approval get/list`只读，可供Skill使用；Skill和MCP在正常流程中禁止grant/revoke，隔离测试只能按上文`--test-auto`门槛执行。

Approval状态为`APPROVED`仍不替代fresh Preflight。只有上述受支持VM、固定cluster、连续尾Worker node或独立node recovery Plan的`READY`结果才能进入Apply；Apply还会在环境锁内再次校验，并创建Operation、journal和Claim。`k8s-1`和`k8s-2` lifecycle Plan不能获批或执行。

## 可选运行日志

默认情况下`upmctl`不创建日志。工程师需要将一次CLI调用与故障单或自动化任务关联时，可显式指定JSONL日志文件：

```bash
install -d -m 700 "$HOME/.local/state/upmctl"
touch "$HOME/.local/state/upmctl/runtime.jsonl"
chmod 600 "$HOME/.local/state/upmctl/runtime.jsonl"

upmctl status \
  --workspace /path/to/deployment/workspace \
  --output json \
  --request-id INC-20260717-001 \
  --log-file "$HOME/.local/state/upmctl/runtime.jsonl"
```

日志只记录`start/complete/error`生命周期、UTC时间、request ID、规范化命令名、退出码和稳定错误码。它不记录命令参数值、workspace、Plan/Approval ID、TTY输入、审批reason、challenge、Approval内容或外部命令输出。因此日志适合用`requestId`关联业务输出和工单，但不能替代Operation journal。

`--log-file`不会污染stdout JSON。文件不存在时CLI以`0600`创建；父目录必须预先存在。为避免凭据泄露和路径劫持，CLI拒绝symlink、非普通文件，以及权限不是`0600`的已有文件。可用以下命令快速检查：

```bash
ls -ld "$HOME/.local/state/upmctl"
ls -l "$HOME/.local/state/upmctl/runtime.jsonl"
tail -n 20 "$HOME/.local/state/upmctl/runtime.jsonl"
```

出现`UPMCTL_LOG_OPEN_FAILED`时，依次确认父目录存在且不是symlink、日志目标是普通文件、权限为`0600`，以及运行用户有写权限。出现`UPMCTL_LOG_WRITE_FAILED`时，检查磁盘空间、文件系统只读状态和配额。显式请求日志后，日志不可安全写入会令命令失败，不会静默转为无日志运行。

M1 已开放环境变更工作流：`cluster deploy/destroy` 通过固定 Vagrant；R3 `node add` 固定执行 Vagrant no-provision 创建、精确命名 provisioner 的 Guest Baseline、Kubespray facts/scale 和最终 verify；R2 `node remove` 通过固定 drain + Kubespray remove-node + Vagrant destroy。Guest Baseline 只选择 `upmctl-rocky-network`、按配置可选的 `upmctl-safe-storage-vg`、`upmctl-disable-swap`、`upmctl-disable-firewalld`、`upmctl-set-rtc-utc` 和 `upmctl-set-timezone`，不执行泛化 `shell` 或 Ansible provisioner。配置要求创建数据盘VG时，CLI会在任何 baseline mutation 前把稳定 `/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_drive-ua-disk-volume-N` allowlist、数量、字节容量、root/mount/signature/PV/VG 状态保存到 journal；只有完整安全的前置证据才允许脚本对同一精确设备数组执行 `pvcreate`/`vgcreate`。Guest Baseline 随后还必须以结构化观察证明 typed 时区、`LocalRTC=no`、NTP/chronyd、swap、firewalld 和数据盘 VG，不能只依赖命令退出 0 或 Node Ready。每一步都会写入 Claim、Operation journal、命令摘要和新鲜 postcondition，发生失败、超时或状态不确定时返回 `FAILED`、`PARTIAL` 或 `INTERRUPTED`，不自动重放。普通Worker lifecycle仍按固定 `cordon -> drain -> halt` / `... -> start -> health/new boot ID -> uncordon` 执行。固定拓扑 cluster start/stop/restart同样使用受控 Vagrant workflow 和 full verify。所有变更都必须经过本机人类TTY Approval、fresh Preflight 和显式 Apply；Addon、MCP、任意参数透传以及直接 VM 生命周期命令仍不支持。

## 构建、发布与安装

本地构建会把版本、Git commit和可重复的UTC构建时间写入二进制。开发版本从
`RELEASE_VERSION`派生，当前为`0.1.3-dev`；默认构建时间取当前源码提交时间。正式发布时
必须使用同一版本 seam 的精确版本：

```bash
make fmt
make check
make test-race
make build-linux-amd64
make release VERSION="$(tr -d '\n' < RELEASE_VERSION)"
```

正式 GitLab 发布从干净提交创建 `upmctl-v<semver>` Tag。Tag Pipeline 会先运行
`release-candidate`，再由 `gitlab-release` 校验同一批包并上传到 Generic Package Registry，
自动创建或补齐 GitLab Release 资产链接；重跑同一 Tag 是幂等的，不会覆盖已有 Release 描述。
Runner 必须使用 `upmctl/.go-version` 锁定的 Go `1.26.5`。详细权限、保留策略和排查步骤见
[`docs/gitlab-ci.md`](docs/gitlab-ci.md)。

`make release`生成：

```text
dist/upmctl_0.1.3_darwin_arm64.tar.gz
dist/upmctl_0.1.3_linux_amd64.tar.gz
dist/upmctl_0.1.3_linux_arm64.tar.gz
dist/kubespray-upm-bootstrap_0.1.3_linux_amd64.tar.gz
dist/SHA256SUMS
```

候选流水线随后生成`dist/release-candidate.json`，以`candidateId`把精确版本、runtime源码
提交、顶层`SHA256SUMS`摘要和两个Linux amd64实测archive绑定为同一个候选身份；正式 Tag
发布会把该清单与四个archive、`SHA256SUMS`一起保存为长期Release资产。

`linux_arm64`包用于aarch64/ARM64 Linux运维主机，例如当前测试环境中的
`localworknode`；`linux_amd64`用于x86-64 Linux，`darwin_arm64`用于Apple Silicon。
`linux/amd64`是等待绑定该archive SHA-256真实验收的Rocky/RHEL 9 E2E候选制品；在验收
报告自动判定PASS并由人类签署前，不得宣称已认证。`darwin/arm64`和`linux/arm64`是经过
构建、格式和包结构验证的实验制品，未进入本次真实环境E2E范围。
每个平台包同时携带`docs/upmctl/`中的部署、使用、故障排除、管理员故事测试计划、
专业测试用例、CLI覆盖矩阵和安全负向测试方案，以及完整的`skills/upmctl-environment/`
Codex Skill。包内还提供`validate-test-environment.sh`、`audit-cli-contract.sh`和
`host-safe-cli-coverage.sh`；测试环境报告模板位于
`docs/upmctl/test-environment-validation-report.md`。
平台包只从`upmctl/docs`复制上述明确列出的交付文档；仓库内部的`upmctl/doc`发布
catalog和历史`test-run-*.md`不进入archive，避免发布证据反向改变被证据绑定的制品。
安装器仍只安装`PREFIX/bin/upmctl`，不会把文档、Skill或验证脚本写入系统目录或Codex配置。
包内`release-manifest.json`绑定版本、commit、构建时间、目标平台、认证等级、archive布局、
内部`SHA256SUMS`和全部支持文件。Linux amd64 bootstrap companion 单独交付
`libvirt_kubespray_setup.sh`、`upm_setup.sh`、`Vagrantfile`、网络模板、运维文档和随包
回归入口；它不是 Darwin/Linux arm64 的认证声明。外层`dist/SHA256SUMS`精确绑定三个
upmctl平台包和一个bootstrap companion包。

工作树存在未提交的`upmctl`、`vagrant_setup_scripts`或许可证变更时，commit字段会带
`-dirty`，避免把CLI或bootstrap companion开发构建误认为来自干净提交。发布流水线可
显式传入`GIT_COMMIT`和`SOURCE_DATE_EPOCH`；正式发布应从已提交的干净工作树构建。

发布构建使用`-trimpath`、关闭VCS自动注入，并固定archive时间、属主、文件顺序和gzip
header。相同源码和相同`VERSION`、`GIT_COMMIT`、`SOURCE_DATE_EPOCH`输入会生成相同
内容的发布包。`make release`也会验证archive路径安全、SHA-256、二进制目标平台、版本元
数据、全部交付手册、测试脚本和Skill目录完整性，并在当前宿主平台执行安装冒烟测试及
离线CLI全命令拒绝契约审计。源码仓库可独立执行
`make test-skill`，使用本机Codex SDK中skill-creator的官方`quick_validate.py`验证Skill；
非默认Codex目录可通过`SKILL_QUICK_VALIDATE=/path/to/quick_validate.py`指定验证器。

安装前先校验下载包：

```bash
shasum -a 256 -c SHA256SUMS       # macOS
sha256sum -c SHA256SUMS            # Linux
tar -xzf upmctl_0.1.3_darwin_arm64.tar.gz
cd upmctl_0.1.3_darwin_arm64
./install.sh --prefix "$HOME/.local"
"$HOME/.local/bin/upmctl" version
```

安装器只写入`PREFIX/bin/upmctl`，要求prefix为绝对路径，拒绝symlink目标，并在复制前后
校验包内二进制。若目标已是同一文件则安全退出；若存在不同版本，默认拒绝覆盖。显式使用
`--replace`时，安装器会先在同目录保存带UTC时间戳的备份，再进行原子替换。系统目录安装
可由工程师显式使用`sudo ./install.sh --prefix /usr/local`，脚本本身不会调用或提升sudo。

Go模块不依赖真实VM执行单元测试。Vagrant、virsh和kubectl通过可替换Runner进行fixture测试。
