# upmctl 部署手册

本文面向负责安装、升级和交付 `upmctl` 的平台工程师。本文覆盖当前 Phase 3a 已实现能力；命令真值以 `capabilities` 的运行结果为准，源码规范位于 `upmctl/specs/v1/cli-contract.md`。

## 1. 交付范围

当前版本是本地、无守护进程的单文件 CLI。它能够：

- 发现 Kubespray UPM 工作区并验证受支持的 `config.rb` 子集；
- 在受管工作区中只读观察 Vagrant、libvirt 和 Kubernetes VM 状态；
- 为 `vm start/stop/restart` 生成不可变 Plan，读取和校验 Plan，并运行只读 Preflight；
- 由本机控制 TTY 上的人类创建或撤销受支持普通Worker R1 `vm.start`及R2 `vm.stop`/`vm.restart`的Approval，及只读查询Approval；
- 对受支持普通Worker `k8s-3..k8s-8`执行固定的R1 `vm.start`或R2 lifecycle Apply：stop为`cordon -> drain -> halt`，restart在此前三步后执行`start -> health/new boot ID verification -> uncordon`；
- 对固定拓扑执行 R3 `cluster.deploy/destroy/start/stop/restart`，对下一个连续尾部普通 Worker 执行 R3 `node.add`，对当前尾部 Worker 执行 R2 `node.remove`；`node.add` 固定执行 VM 创建、命名 Guest Baseline provisioner、安全数据盘前置检查、Kubespray facts/scale 和最终验证，这些动作均必须经过 Plan、fresh Preflight、Approval、Claim 和 Operation；
- 对终态`PARTIAL`/`INTERRUPTED` node Operation，仅可使用显式R2 `plan node recover-add|recover-remove --operation-id`生成独立恢复Plan；它仍需新的人工Approval、fresh READY、Claim和Operation，绝不是旧Operation resume或底层命令重放；
- 读取Operation；cancel只阻止未开始步骤，观察式resume适用于`vm.start`和固定cluster start/stop/restart的receipt-bound恢复；普通Worker vm.stop/vm.restart、node及environment Operation不支持resume。唯一内部例外是已Claim普通`node.remove`成功destroy receipt后的四文件publication崩溃续接：管理员只能重复同一Apply，CLI只收敛allowlist本地文件和缺失journal/只读verify，不重放外部mutation、不创建新授权工件。

当前版本明确不支持 Addon 安装/升级/卸载、MCP 写操作、通用 VM create/destroy、直接 `vm start/stop/restart/ssh` 和任意 provider/命令参数透传。可执行 lifecycle 范围严格限定为受管 libvirt 普通 Worker `k8s-3..k8s-8`、固定拓扑 cluster workflow 和连续尾 Worker node workflow：`k8s-1` 单节点 lifecycle 始终拒绝，R3 `k8s-2`、范围外、漂移或不安全 Plan 保持 `BLOCKED` / `UPMCTL_PLAN_ONLY_CAPABILITY`，且不产生目标环境副作用。

只有已批准且 fresh Preflight 为 `READY` 的受支持 Plan 才能执行。这是可失效的预检结论，Apply 仍会在环境锁内重新校验。固定 `cluster.deploy` 已在 192.168.21.95 完成真实清理、部署、Operation 和最终 `verify/report` 验收；其余 cluster 动作、Worker lifecycle 和 node 增减仍按独立测试记录判定，不能用一次 deploy 证据替代。

不要使用 legacy Shell、直接调用 Vagrant/Kubespray，或手工修改 `.upmctl` 文件来补齐上述缺口。完整边界见源码中的 `upmctl/specs/v1/cli-contract.md` 和 `upmctl/specs/v1/state-and-safety.md`。

## 2. 支持平台和依赖

### 2.1 正式支持矩阵

| 项目 | 当前交付支持 |
| --- | --- |
| 真实E2E候选平台 | Rocky Linux 9 / RHEL 9，x86_64 / amd64；须由绑定archive SHA-256的PASS报告授予认证 |
| 可构建实验制品 | Darwin arm64、Linux arm64；未经过本次真实环境E2E |
| 虚拟化 | libvirt |
| VM 编排 | Vagrant |
| Kubernetes 编排 | Kubespray |
| 容器运行时 | containerd |
| Go 源码构建 | Go 1.26.5（由 `upmctl/.go-version` 和 `go.mod` 固定发布工具链） |

Darwin/Linux都有控制TTY实现，开发者可以在macOS构建和运行基础命令；这不等同于三个制品都完成生产认证。`linux/amd64`的manifest标记为`rocky9-e2e-candidate`，只有绑定该不可变archive SHA-256的测试环境报告自动判定PASS并完成人工签署后，才能授予本次认证。`darwin/arm64`和`linux/arm64`标记为`experimental-build-only`。

### 2.2 运行时依赖

`upmctl` 本身不需要常驻服务。二进制启动不依赖 Go，但不同命令需要以下程序位于执行用户的 `PATH`：

| 依赖 | 用途 | 何时必须 |
| --- | --- | --- |
| `vagrant` | VM 状态、`ssh-config` endpoint 元数据、固定 `vagrant ssh NODE -c true` 可达性探针 | 受管 VM 观察、Plan、Preflight |
| `vagrant-libvirt` 插件 | Vagrant 的 libvirt provider | libvirt 测试环境 |
| OpenSSH 客户端 `ssh` | 由 `vagrant ssh` 使用；只执行固定 `true` 探针 | running VM 的完整健康判定 |
| `virsh` | VM UUID、状态、资源和磁盘观察 | 受管 VM 观察、Plan、Preflight |
| `kubectl` | 使用工作区绑定的 kubeconfig 查询 Node | 受管 VM 观察、Plan、Preflight |
| `sha256sum` | 验证 Linux Release 文件 | 从 tarball 安装 |
| `tar` | 解包 Release | 从 tarball 安装 |
| `git`、Go 1.26.5、`make`、Bash | 拉取、构建和运行门禁 | 仅源码安装 |

`upmctl` M1 将受管 Vagrant/libvirt 环境固定在系统连接 `qemu:///system`：只读 `virsh` 观察显式使用该 URI，Vagrant mutation 也以 `LIBVIRT_DEFAULT_URI=qemu:///system` 运行。M1 不支持 `qemu:///session`、`qemu+ssh://...` 或其他本地/远程 libvirt URI，也不支持通过调用方环境切换 provider 连接。CLI 仍从执行用户的 `PATH` 解析依赖并使用该用户的 Vagrant home 和网络环境；应由拥有测试工作区及其 `.vagrant` 元数据、并能读取绑定 kubeconfig 的同一非 root 用户运行。不要给二进制设置 SUID、文件 capabilities，也不要日常使用 `sudo upmctl`；这样会改变 Vagrant 上下文并产生 root 所有的控制状态。

安装前检查：

```bash
uname -s
uname -m
command -v vagrant
command -v ssh
command -v virsh
command -v kubectl
vagrant --version
vagrant plugin list
ssh -V
virsh --connect qemu:///system uri
kubectl version --client
```

`vagrant plugin list`应包含`vagrant-libvirt`。Vagrant、插件、OpenSSH、libvirt和kubectl版本应记录在测试环境验证报告或组织批准的兼容矩阵中；`release-manifest.json`只声明本CLI制品自身，不伪造外部依赖版本。

`node.add` 不接受调用者指定的 provisioner。当前二进制固定先运行
`vagrant up NODE --provider=libvirt --no-provision`，再以 `--provision-with` 精确选择
`upmctl-rocky-network,upmctl-disable-swap,upmctl-disable-firewalld,upmctl-set-rtc-utc,upmctl-set-timezone`；
当 `createVolumeGroup=true` 时，在 network 后插入 `upmctl-safe-storage-vg`。它不会选择泛化
`shell` 或 Vagrant `ansible` provisioner。

数据盘 VG 初始化前，CLI 先通过固定只读 `vagrant ssh` 观察并把
`STORAGE_PRECONDITION` / `storagePrecondition` 写入 Operation journal。只允许声明数量的
`/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_drive-ua-disk-volume-N` 连续映射；数量、唯一性、
精确字节容量、非 root、未挂载、无签名、无已有 PV/VG 且目标 VG 不存在必须全部成立。
Vagrantfile 在 mutation 前复核同一条件，只对精确 allowlist 设备数组执行
`pvcreate`/`vgcreate`；不扫描其他非 root 磁盘，不使用 `--force` 或 wipe。任一前置检查失败都
必须在 facts/scale 前以 `ENVIRONMENT_STORAGE_PRECONDITION_FAILED` 终止。

命名 provisioner receipt 后，CLI 以固定只读 `vagrant ssh` 探针生成 Guest Baseline 后置
证据；Kubespray facts/scale 只能在存储前置证据（配置要求时）和 Guest 后置证据都完整后
开始。交付前必须审阅 companion 中上述全部命名 provisioner，且工作区 Vagrantfile 与被测
companion 的 commit 和 archive 摘要一致。
上述 argv 只用于审阅封闭执行边界；部署或恢复时不得绕开 Plan/Approval/Operation 手工运行。

## 3. Release tarball 安装

### 3.1 Release 接收门禁

可交付 Release 至少应提供：

```text
upmctl_<version>_linux_amd64.tar.gz
kubespray-upm-bootstrap_<version>_linux_amd64.tar.gz
SHA256SUMS
```

tarball 解包后必须在唯一顶层目录中包含`upmctl`、`install.sh`、`release-manifest.json`、内部`SHA256SUMS`、三本手册、测试验证脚本与报告模板，以及完整的`skills/upmctl-environment/`目录。`release-manifest.json`必须声明版本、commit、构建时间、平台、认证等级、archive名、顶层目录、内部校验文件和支持文件清单。

bootstrap companion 必须包含`libvirt_kubespray_setup.sh`、`upm_setup.sh`、
`Vagrantfile`、NAT/Bridge模板、README、随包回归入口、独立`release-manifest.json`和内部
`SHA256SUMS`。两个Linux amd64 archive必须绑定同一版本和Git commit。
运行随包 `libvirt_kubespray_setup.sh` 时，clone/update 的工作区只提供 Kubespray 基础
代码；生成配置所用的网络模板、工作区 `Vagrantfile` 和工作区 `upm_setup.sh` 必须来自
已经校验的 companion 解包目录，不能从远端分支中的同名文件取代它们。

先把 tarball 和 `SHA256SUMS` 放在一个空目录中，并验证下载结果：

```bash
VERSION=0.1.3
ARCHIVE="upmctl_${VERSION}_linux_amd64.tar.gz"
BOOTSTRAP_ARCHIVE="kubespray-upm-bootstrap_${VERSION}_linux_amd64.tar.gz"

grep "  ${ARCHIVE}$" SHA256SUMS | sha256sum -c -
grep "  ${BOOTSTRAP_ARCHIVE}$" SHA256SUMS | sha256sum -c -
tar -tzf "${ARCHIVE}"
tar -tzf "${BOOTSTRAP_ARCHIVE}"
```

bootstrap companion 的完整脚本必须由将来拥有工作区的非 root 运维用户从控制 TTY
运行。脚本会对包安装、SELinux、系统服务和 libvirt 网络使用 `sudo`，但不会把用户级
Vagrant、pyenv、Kubeconfig 或工作区切换到 root。不要运行 `sudo
./libvirt_kubespray_setup.sh`，也不要配置永久 `NOPASSWD: ALL`。`-y` 只处理配置确认，
不表示 sudo 可以脱离 TTY：

```bash
BOOTSTRAP_STAGE="$(mktemp -d)"
tar -xzf "${BOOTSTRAP_ARCHIVE}" -C "${BOOTSTRAP_STAGE}"
BOOTSTRAP_ROOT="${BOOTSTRAP_STAGE}/kubespray-upm-bootstrap_${VERSION}_linux_amd64"
(cd "${BOOTSTRAP_ROOT}" && sha256sum -c SHA256SUMS)
test "$(id -u)" -ne 0
sudo -v
cd "${BOOTSTRAP_ROOT}"
./libvirt_kubespray_setup.sh -y -n nat -p calico
```

远程执行时应直接 SSH 到该运维用户并显式分配 TTY。若组织要求无人值守，只能使用经过
审核且限定主机 bootstrap 命令的 sudo 策略；companion 会在无 TTY 且无法 `sudo -n`
时于任何宿主机变更前明确失败。bootstrap 完成后，日常 `upmctl` 必须继续由同一非 root
用户运行。

以下任一情况必须停止安装：

- 校验和不通过，或 `SHA256SUMS` 中没有该 tarball；
- tarball 包含绝对路径、`..` 路径逃逸、设备文件或意外的可执行文件；
- 缺少 Release manifest，或 manifest 的平台不是 `linux/amd64`；
- Release 的来源、签名或审批无法按组织供应链策略确认。

在暂存目录解包，然后安装系统级二进制：

```bash
STAGE="$(mktemp -d)"
tar -xzf "${ARCHIVE}" -C "${STAGE}"
ROOT="${STAGE}/upmctl_${VERSION}_linux_amd64"
test -f "${ROOT}/release-manifest.json"
grep -F '"validationTier": "rocky9-e2e-candidate"' "${ROOT}/release-manifest.json"
(cd "${ROOT}" && sha256sum -c SHA256SUMS)
sudo "${ROOT}/install.sh" --prefix /usr/local
```

还必须取得引用同一`${ARCHIVE}` SHA-256的测试环境验收报告；候选manifest自身不能证明E2E
通过。不要使用`find`结果猜测二进制路径，也不要绕过包内安装器。完成后使用普通运行用户验证：

```bash
command -v upmctl
ls -l /usr/local/bin/upmctl
LOG_DIR="${HOME}/.local/state/upmctl"
LOG_FILE="${LOG_DIR}/runtime.jsonl"
install -d -m 0700 "${LOG_DIR}"

upmctl version --output json --request-id deploy-install-version-001 \
  --log-file "${LOG_FILE}"
upmctl capabilities --output json
stat -c '%a %U %G %n' "${LOG_DIR}" "${LOG_FILE}"
tail -n 2 "${LOG_FILE}"
```

正式Release的`version`、`gitCommit`和`buildDate`应与manifest一致，且`gitCommit`、`buildDate`不应为`unknown`。待验收目标的`platform`必须为`linux/amd64`且`validationTier=rocky9-e2e-candidate`，`apiVersion`当前应为`upmctl.upm.io/v1alpha1`。最终认证来自绑定archive SHA-256的PASS报告与人工签署，不来自manifest自证。不要仅以命令退出码0判断安装正确。

日志目录必须是运行用户所有的真实目录，建议权限 `0700`。日志文件不存在时由 CLI 以 `0600` 创建；上述冒烟应产生同一 `requestId` 的 `start` 和 `complete` 两个 JSONL 事件，且不会污染 stdout 的 Version JSON。默认不指定 `--log-file` 时，CLI 不创建任何日志。

### 3.2 无 root 的用户级安装

不能写 `/usr/local/bin` 时，可安装到用户目录：

```bash
"${ROOT}/install.sh" --prefix "${HOME}/.local"
export PATH="${HOME}/.local/bin:${PATH}"
upmctl version --output json
```

应通过 shell profile 或受管环境配置持久设置 `PATH`。不要把二进制复制到部署工作区或 `.upmctl` 中。

## 4. 从源码构建和安装

源码构建适用于开发验证或组织内部的可复现构建。正式生产交付应从已审核的 tag/commit 构建，并记录工具链版本和构建日志。

```bash
git clone <approved-kubespray-upm-repository-url>
cd kubespray-upm
git checkout <approved-tag-or-commit>
git status --short

cd upmctl
cat .go-version                 # 1.26.5
./scripts/check-go-toolchain.sh
go version
go env GOOS GOARCH
make check
make build-linux-amd64
```

`git status --short` 必须为空。`make check` 当前包括格式、vet、单元测试、race、契约测试、legacy Shell 回归和本机构建。Linux amd64 交叉构建输出默认为：

`check-go-toolchain.sh` 是发布构建的强制前置条件；不要用其他 Go patch 版本生成正式 archive。`go.mod` 的 `go 1.24.0`
仍表示最低语言/模块兼容版本，不是发布构建版本。

```text
upmctl/bin/upmctl-linux-amd64
```

Makefile 的开发构建从`RELEASE_VERSION`派生当前的`0.1.3-dev`，commit缺失时仍使用
`unknown`。制作正式内部制品时应显式注入经过审核的版本、commit 和 UTC 构建时间：

```bash
VERSION=<approved-version>
GIT_COMMIT="$(git rev-parse HEAD)"
BUILD_DATE="$(date -u +%Y-%m-%dT%H:%M:%SZ)"

CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath \
  -ldflags "-s -w \
  -X github.com/upmio/kubespray-upm/upmctl/internal/buildinfo.Version=${VERSION} \
  -X github.com/upmio/kubespray-upm/upmctl/internal/buildinfo.GitCommit=${GIT_COMMIT} \
  -X github.com/upmio/kubespray-upm/upmctl/internal/buildinfo.BuildDate=${BUILD_DATE}" \
  -o bin/upmctl-linux-amd64 ./cmd/upmctl

sha256sum bin/upmctl-linux-amd64
```

随后在目标 Linux amd64 测试主机上执行安装和版本验证，不应把在 macOS 上交叉构建成功当作目标主机运行验证：

```bash
sudo install -o root -g root -m 0755 bin/upmctl-linux-amd64 /usr/local/bin/upmctl
upmctl version --output json
upmctl capabilities --output json
```

## 5. 测试环境部署

### 5.1 选择运行身份和工作区

设置测试工作区的绝对路径：

```bash
WORKSPACE=/absolute/path/to/vagrant_setup_scripts/kubespray-upm
test -d "${WORKSPACE}"
test -f "${WORKSPACE}/Vagrantfile"
test -f "${WORKSPACE}/vagrant/config.rb"
```

不要依赖当前目录猜测环境；所有验收命令都显式传入 `--workspace "${WORKSPACE}"`。不要在共享、生产或身份不明的工作区进行首次验证。

若该测试工作区是legacy环境，先由人类工程师在本机控制TTY执行安全接管：

```bash
upmctl environment adopt \
  --environment-id env-test-lab \
  --workspace "${WORKSPACE}"
```

CLI会在TTY展示canonical workspace、文件摘要和全部libvirt UUID，并要求非空reason和随机typed challenge。它拒绝Skill/MCP/pipe/CI、其他或混合provider、未知/缺失节点、非法/重复UUID、symlink、不安全config和已有控制状态。Adopt不执行Vagrant、virsh或kubectl，也不修改VM/Kubernetes；唯一写入是：

```text
<workspace>/.upmctl/state.json
```

该文件以`0700/0600`权限绑定工作区绝对身份、`Vagrantfile`、`vagrant/config.rb`、存在的受支持kubeconfig摘要、VM UUID及actor/reason/typed-challenge审计证据。**不要手工创建、复制或编辑该文件。** 若Adopt拒绝，先按稳定错误码修复legacy身份问题，再由人类重新运行。

Adopt只建立环境身份，不会从legacy `config.rb`猜测或生成typed配置。接管成功后，管理员必须
评审并发布与`config.rb`兼容见证完全一致的`EnvironmentConfig`，mutation Plan才可用：

```bash
CONFIG_SOURCE=/secure/reviewed/environment-source.yaml
TYPED_CONFIG="${WORKSPACE}/.upmctl/environment-config.json"

upmctl config validate --file "${CONFIG_SOURCE}" --output json \
  --request-id deploy-typed-config-validate-001

test ! -e "${TYPED_CONFIG}"
upmctl config init \
  --file "${TYPED_CONFIG}" \
  --from "${CONFIG_SOURCE}" \
  --non-interactive \
  --output json \
  --request-id deploy-typed-config-init-001

test "$(stat -c '%a' "${TYPED_CONFIG}")" = 600
```

SOURCE的`metadata.environmentId`必须等于Adopt的环境ID，并显式包含与`config.rb`一致的
provider、拓扑、guest OS、时区、资源、数据盘、网络、Kubernetes版本、CNI和features；
`subnet_split4=N`对应`nodeAddressStart=N+1`。若legacy配置的任一代理字段非空，`spec.proxy`
必须存在且只能使用`localFile`引用，不能内联代理URL。应按安全契约预创建由root或当前操作者
拥有、权限为`0600`的本地JSON secret文件；当前v0.1.3仍只静态校验引用形状和legacy代理是否存在，
不会读取该文件，`secrets=NOT_CHECKED`也不能证明值或权限有效。当前legacy代理值仍由受审阅的
`config.rb`提供给既有脚本流程。`config init`从不覆盖已有目标；缺少typed配置时Plan返回
`UPMCTL_ENVIRONMENT_CONFIG_REQUIRED`，与legacy不一致时返回
`UPMCTL_ENVIRONMENT_CONFIG_MISMATCH`。不要通过手工编辑目标文件绕过评审和规范化发布。

### 5.2 二进制和上下文冒烟

```bash
LOG_DIR="${HOME}/.local/state/upmctl"
LOG_FILE="${LOG_DIR}/runtime.jsonl"
install -d -m 0700 "${LOG_DIR}"

upmctl version --output json --request-id deploy-version-001 --log-file "${LOG_FILE}"
upmctl capabilities --output json --request-id deploy-capabilities-001
upmctl context discover --workspace "${WORKSPACE}" --output json --request-id deploy-context-001
upmctl config validate --workspace "${WORKSPACE}" --output json --request-id deploy-config-001

test "$(stat -c '%a' "${LOG_DIR}")" = 700
test "$(stat -c '%a' "${LOG_FILE}")" = 600
tail -n 2 "${LOG_FILE}"
```

交付验收至少确认：

- 版本、commit、构建时间、平台和 API 版本符合 Release manifest；
- `capabilities.data.phase` 与 Release 说明一致；
- 上下文返回的 `workspace` 是预期绝对路径，没有指向其他 checkout；
- 完整测试要求 `trust=MANAGED_VALID`、`managed=true` 且 `environmentId` 非空；
- legacy配置验证为安全、完整、有效，并且`${WORKSPACE}/.upmctl/environment-config.json`
  已按5.1发布、权限为`0600`。Legacy只读结果或`MANAGED_VALID`本身都不代表mutation Plan已就绪。
- 可选日志文件只有允许的生命周期字段，包含 `deploy-version-001` 的 `start/complete`，不包含工作区、参数值或环境数据。

### 5.3 真实环境只读验证

以下命令会在 `MANAGED_VALID` 工作区执行真实的只读 `vagrant`、`virsh` 和 `kubectl` 查询，但不会改变 VM 或 Kubernetes。对于 running VM，观察会先读取 `vagrant ssh-config NODE`，再执行固定 `vagrant ssh NODE -c true`；只有探针成功才设置 `sshState=reachable`，并允许判定 `RUNNING_HEALTHY`。该探针不接受用户命令、不读取 Guest 文件、不使用 `sudo`：

```bash
upmctl status --workspace "${WORKSPACE}" --output json --request-id deploy-status-001
upmctl vm list --workspace "${WORKSPACE}" --output json --request-id deploy-vm-list-001
upmctl vm status --workspace "${WORKSPACE}" --output json --request-id deploy-vm-status-001
upmctl vm inspect k8s-1 --workspace "${WORKSPACE}" --output json --request-id deploy-vm-inspect-001
```

检查 `findings`、不完整数据源、Vagrant/libvirt 状态差异、VM UUID、磁盘、SSH `endpoint-configured/reachable/unavailable` 状态和 Kubernetes Node 对应关系。仅有 endpoint 不能证明可达；固定 SSH 探针失败的 running VM 应为 `RUNNING_DEGRADED`。`status` 成功不等于 CNI、Addon 或业务端点已完成验收。

### 5.4 Plan、Preflight 和 Approval 验证

选择测试环境中一个确实处于 poweroff、且允许生成测试 Plan 的 Worker，例如 `k8s-3`。该步骤只生成不可执行控制面状态，不会启动 VM：

```bash
upmctl plan vm start --node k8s-3 --workspace "${WORKSPACE}" \
  --output json --request-id deploy-plan-001
```

只有结果为 `ACTION_REQUIRED` 时才会在 `.upmctl/plans/` 创建 Plan。保存返回的 `planId`，随后验证：

```bash
PLAN_ID=<plan-id-from-output>
upmctl plan get "${PLAN_ID}" --workspace "${WORKSPACE}" --output json --request-id deploy-plan-get-001
upmctl plan validate "${PLAN_ID}" --workspace "${WORKSPACE}" --output json --request-id deploy-plan-validate-001
```

本步骤尚未创建 Approval，因此预期 `approvalStatus=MISSING`、`applyDecision=BLOCKED` 且退出码为 3。测试脚本必须显式核对 JSON，而不能把退出码 3 误判为安装失败；获批的普通 Worker R1 `vm.start` 若 fresh Preflight 返回 `READY`，会以退出码 0 返回。本部署验收流程除非取得明确变更授权，否则不得继续 Apply：

```bash
set +e
upmctl preflight --plan-id "${PLAN_ID}" --workspace "${WORKSPACE}" \
  --output json --request-id deploy-preflight-001
PREFLIGHT_RC=$?
set -e
test "${PREFLIGHT_RC}" -eq 3
```

Approval 写操作必须由人类直接在本机交互终端执行，不能放入部署脚本、CI、管道、`expect`、Agent 或 MCP：

```bash
upmctl approval grant --plan-id "${PLAN_ID}" --workspace "${WORKSPACE}" \
  --output json --request-id deploy-approval-grant-001
```

操作员应阅读 Plan 摘要，在控制 TTY 输入非空 reason，并精确输入随机 challenge。保存返回的 `approvalId`，再运行只读查询：

```bash
APPROVAL_ID=<approval-id-from-output>
upmctl approval get "${APPROVAL_ID}" --workspace "${WORKSPACE}" --output json
upmctl approval list --plan-id "${PLAN_ID}" --workspace "${WORKSPACE}" --output json
```

Approval 默认最多有效 10 分钟且不超过 Plan 到期时间；同一 Plan 不能重复审批或续期。若验收需要撤销测试，同样必须由人类在控制 TTY 运行：

```bash
upmctl approval revoke "${APPROVAL_ID}" --workspace "${WORKSPACE}" --output json
```

Approval/Revocation 是本机人工意图的审计证据，不是强身份认证，也不是执行许可。验收结束时不得运行 legacy 变更脚本或直接执行 `vagrant up` 来“完成”该 Plan。

### 5.5 部署验收记录

交付记录应保存以下信息，并按组织策略脱敏和限制访问：

- tarball 和二进制 SHA-256；
- `version` 与 `capabilities` JSON；
- 测试主机 OS/架构及 Vagrant、libvirt、kubectl 版本；
- 工作区绝对路径、`environmentId` 和信任状态；
- 每条命令的 `requestId`、时间、退出码和 stdout/stderr；
- 使用 `--log-file` 时对应的本地生命周期 JSONL；
- Plan/Approval 标识、风险、状态和到期时间；
- 明确声明目标 VM/Kubernetes **未发生变更**。

若维护窗口包含真实 `node.add`，记录中还必须保存新五步 Plan、ApplyResult、完整
OperationInspection 和 journal，并单独核对 `NODE_ADD_GUEST_BASELINE` 的 command receipt 与
后置 `guestBaseline`：`complete=true`、观察时区等于 `expectedTimeZone`、`localRTC=no`、NTP
启用且同步、chronyd active/enabled、swap disabled、firewalld inactive，以及配置要求时
`expectedVolumeGroup` 出现在 `observedVolumeGroups`。同时保存最终 VM UUID、Node UID、
InternalIP、boot ID、Ready/CNI/关键 DaemonSet、`verify` 和 `report` 证据。

若 `createVolumeGroup=true`，还必须证明命令 receipt 之前恰有一份
`phase=STORAGE_PRECONDITION` 且 `storagePrecondition.complete=true` 的 journal 观察；其
`expectedCount`、`expectedSizeBytes`、`expectedVolumeGroup` 必须与 typed 配置一致，
`matchedStableIdCount` 和 devices 数量必须等于声明数量，所有 stable ID 都属于受管连续
by-id allowlist，所有设备必须非 root、未挂载、无签名、无已有 PV/VG，且 findings 为空。

目前此五步 Guest Baseline 改动只有本地自动化/fixture 证据；新的 Linux amd64 候选尚未在
`192.168.20.91` 完成这条真实链路。不得用改动前的四步 `node.add` 记录、直接执行 shell
provisioner 的诊断结果或现有节点健康状态替代新候选验收。

不要收集 kubeconfig 内容、私钥、Vagrant SSH 私钥、令牌或未脱敏的凭据。

## 6. Codex Skill 安装

Skill 是 CLI 的安全工作流封装，不包含 CLI 二进制，也不扩展 CLI 能力。先完成二进制安装，再从同一 Release 或同一审核 commit 安装 Skill。

仓库中的 Skill 源目录为：

```text
skills/upmctl-environment/
```

安装到个人 Codex 目录：

```bash
CODEX_HOME="${CODEX_HOME:-${HOME}/.codex}"
SKILL_STAGE="${CODEX_HOME}/skills/upmctl-environment.new"
SKILL_TARGET="${CODEX_HOME}/skills/upmctl-environment"

install -d -m 0755 "${CODEX_HOME}/skills"
cp -R skills/upmctl-environment "${SKILL_STAGE}"
test -f "${SKILL_STAGE}/SKILL.md"
test -f "${SKILL_STAGE}/references/phase-2b2b2-contract.md"
```

首次安装时将暂存目录改名为目标目录：

```bash
mv "${SKILL_STAGE}" "${SKILL_TARGET}"
```

升级 Skill 时，不要在原目录内混合覆盖。先退出正在使用该 Skill 的 Codex 任务，将原目录改名留作回滚，再把暂存目录改名到目标路径。重新启动或刷新 Codex 后，确认 `upmctl-environment` 可被发现。

Skill 必须与 CLI Phase 一致。当前 Skill 不得代替人类调用 `environment adopt`或`approval grant/revoke`，不得模拟 TTY，也不得回退直接调用 Vagrant、virsh、kubectl、Helm、Ansible 或 legacy Shell 执行变更。详细约束位于源码中的 `upmctl/skills/upmctl-environment/SKILL.md`。

## 7. 安装和状态目录

### 7.1 主机目录

| 路径 | 建议属主/权限 | 内容 |
| --- | --- | --- |
| `/usr/local/bin/upmctl` | `root:root`, `0755` | 系统级 CLI 二进制 |
| `~/.local/bin/upmctl` | 当前用户, `0755` | 可选用户级 CLI 二进制 |
| `~/.local/state/upmctl/` | 当前用户, `0700` | 建议的可选运行日志目录 |
| `~/.local/state/upmctl/runtime.jsonl` | 当前用户, `0600` | 显式启用的本地生命周期日志 |
| `$CODEX_HOME/skills/upmctl-environment/` | 当前用户, 目录通常 `0755` | 可选 Codex Skill |

当前版本不安装 systemd unit，不监听端口，不创建全局配置目录，也不写 `/var/log`。

运行日志是显式 opt-in 能力：不传 `--log-file` 时不会创建日志。CLI 不自动创建日志父目录，也不会自动修正已有文件权限。父目录必须预先存在且是实际目录；已有日志目标必须是权限**恰好**为 `0600` 的普通文件。CLI 拒绝 symlink、目录、设备、FIFO、其他非普通文件以及非 `0600` 的已有文件。

显式请求日志但无法安全打开时，命令返回 `UPMCTL_LOG_OPEN_FAILED` 和退出码 70，不会静默降级成无日志运行。已经打开但写入失败时返回 `UPMCTL_LOG_WRITE_FAILED`。应检查目录身份、属主、权限、磁盘空间、配额和只读文件系统，不要通过放宽到 `0644/0666` 或替换成 symlink 规避。

日志只记录 `logVersion/timestamp/requestId/command/event/exitCode/errorCode`。它不记录参数值、workspace、Plan/Approval ID、TTY 输入、审批 reason、challenge、完整控制工件或外部命令输出，因此只能用于用 `requestId` 关联故障，不能替代 Operation journal 或安全审计系统。

### 7.2 工作区控制状态

```text
<workspace>/.upmctl/
├── state.json
├── plans/<plan-id>.json
├── approvals/by-plan/<plan-id>.json
├── admissions/<plan-id>.json
├── operations/by-id/<operation-id>/
│   ├── operation.json
│   └── journal/<sequence>.json
└── locks/<environment-id>/fencing/<token>.token
```

- `.upmctl` 及新增控制目录由实现按 `0700` 创建；新增工件按 `0600` 写入。
- `state.json` 是受信任环境身份，不是普通用户配置。
- Plan、Approval、Revocation、Plan Claim 和 Operation journal 是不可变、原子、禁止覆盖的审计工件。
- symlink、路径逃逸、非普通文件、不安全权限/身份、重复 JSON key、未知字段和摘要不匹配会被拒绝。
- `operations/`、lock 和 Plan Claim 由受支持的 VM、cluster 和 node Apply 创建；`verify`/`report generate` 为只读，不创建 `reports/` 控制目录，报告直接写入 stdout 或调用方指定的文件。

不要更改这些权限，不要把 `.upmctl` 放到共享写目录，不要通过 NFS/同步盘复制活动控制状态，不要手工删除或修复工件。备份时应保持目录权限并把内容视为敏感审计数据。

## 8. 升级

升级前：

1. 阅读目标 Release 的兼容性和 schema 变更说明。
2. 记录当前 `upmctl version --output json` 和 `upmctl capabilities --output json`。
3. 确认目标二进制的 SHA-256、平台、commit 和构建时间。
4. 完成当前人工审批交互；不要在交互中途替换二进制。
5. 不修改或迁移 `.upmctl`，除非 Release 提供单独且已审核的迁移步骤。

保留旧二进制并原子替换：

```bash
OLD_VERSION="$(upmctl version --output json | sed -n 's/.*"version": "\([^"]*\)".*/\1/p')"
sudo install -d -o root -g root -m 0755 /usr/local/lib/upmctl
sudo install -o root -g root -m 0755 /usr/local/bin/upmctl \
  "/usr/local/lib/upmctl/upmctl-${OLD_VERSION}"
sudo install -o root -g root -m 0755 <new-upmctl-binary> /usr/local/bin/upmctl.new
sudo mv /usr/local/bin/upmctl.new /usr/local/bin/upmctl
```

升级后重新运行版本、能力、显式工作区发现和只读状态验证。确认 `apiVersion`、能力变化及旧 Plan/Approval 的读取行为符合 Release 说明。不要假设新旧二进制可以双向读取所有控制工件。

本版本仍允许读取旧四步 `node.add` Operation，以保留历史 journal 审计；这只表示工件可读，
不表示旧 Operation 具备 Guest Baseline 证据。新二进制只创建五步 `node.add` Operation，且不应
执行升级前遗留的未 Claim 四步 Plan。升级时列出所有未 Claim `node.add` Plan，保留其原始
文件用于审计但停止使用；从当前现场重新规划并由人类重新 Approval。不要修改旧 Plan 的
steps 或摘要以强行通过校验。

## 9. 回滚

只有在 Release 说明确认 schema/API 向后兼容时才回滚二进制。回滚不会、也不应回滚 `.upmctl` 审计状态：

```bash
sudo install -o root -g root -m 0755 \
  "/usr/local/lib/upmctl/upmctl-<old-version>" /usr/local/bin/upmctl.new
sudo mv /usr/local/bin/upmctl.new /usr/local/bin/upmctl
upmctl version --output json
upmctl capabilities --output json
```

若旧版本不能安全解析新版本创建的 Plan、Approval 或 Admission，停止操作并恢复新二进制；不要编辑 JSON 以强行兼容。

Skill 回滚应使用与旧 CLI 同一 Release 的完整 Skill 目录。不要只回滚 `SKILL.md` 而保留新版 references。

## 10. 卸载

卸载二进制前记录版本和安装路径。系统级卸载需要组织批准：

```bash
command -v upmctl
upmctl version --output json
sudo rm /usr/local/bin/upmctl
```

用户级安装则删除 `~/.local/bin/upmctl`。Codex Skill 可单独移除 `$CODEX_HOME/skills/upmctl-environment/`。

默认**不要删除**任何工作区的 `.upmctl`、`.vagrant`、inventory、kubeconfig、VM 或 libvirt 资源。卸载 CLI 不等于销毁环境；`.upmctl` 包含环境身份和不可变审计记录。若确需清除控制状态，应走独立的数据保留、审批和审计流程，确认没有其他操作者或版本仍在使用后再执行。

## 11. 安全边界和交付判定

部署验收通过必须同时满足：

- Release 来源、校验和、平台、版本、commit 和构建时间均已验证；
- 二进制由预期非 root 运行用户调用，外部依赖与 libvirt/Vagrant 上下文正确；
- 显式工作区为 `MANAGED_VALID`，文件摘要和 VM 身份绑定有效；
- 当前开放的发现、配置、真实只读观察、Plan 读取/校验、Preflight 和人工 Approval 流程已按本手册验证；
- `capabilities` 明确显示 VM、cluster、node、verify 和 report 能力可用，而 Addon 和 MCP 仍不可用；
- 验收证据可按 `requestId` 追踪；host-safe验收必须证明未修改目标VM/Kubernetes，任何授权lifecycle E2E则必须另存Plan、Approval、Operation及前后身份/健康证据。

如果测试环境只有 legacy 工作区、Release 构建信息仍为 `unknown`、真实依赖未连接、控制 TTY 未由人类验证，或只运行了 fixture/单元测试，则只能标记为“开发验证通过”，不能标记为“测试环境交付验收通过”。

普通`node.remove` publication续接的单元/故障注入通过也只能证明本地协议；它不替代维护窗口内的
真实VM/Kubernetes破坏性验证。生产或测试环境发生该窗口时，使用发布版本按用户手册重复同一已Claim
Apply，并把Operation、requestId、manifest/marker元数据和三源只读观察作为审计证据；不要用旧脚本
或直接Vagrant/Kubespray命令“补齐”状态。
