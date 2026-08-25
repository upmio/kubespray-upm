# 192.168.21.95 CD 真实环境测试计划

本计划定义 upmctl 候选制品在测试主机 192.168.21.95 上的 CD 验收。它验证的是
GitLab Pipeline 构建出的 Linux amd64 二进制，而不是 Runner 工作目录中的源码副本。

## 测试前提

- GitLab Runner 标签为 upmctl-test，以非 root gitlab-runner 身份运行。
- UPMCTL_TEST_WORKSPACE 指向已由人类在 TTY 中接管的工作区，例如
  /root/kubespray-upm-current/vagrant_setup_scripts/kubespray-upm。
- 测试工作区的 MANAGED_VALID、配置摘要、Vagrant 元数据、libvirt 只读观察和绑定
  kubeconfig 已由管理员按最小权限提供给 Runner。
- Runner 的 VAGRANT_HOME 包含与测试环境匹配的 vagrant-libvirt 插件上下文。
- 目标工作区的维护窗口已关闭；该 CD 门禁不允许任何 VM 或 Kubernetes 变更。

## Pipeline 流程

1. verify 阶段运行 Go test、race、vet、CLI 契约和 fixture。
2. package 阶段构建 linux/amd64 候选制品，并将 version 中的 commit 固定为
   CI_COMMIT_SHA。
3. 人类在非补证的默认分支 Pipeline 或 Tag 上点击 deploy-test-artifact；受保护默认分支的
   Web 补证 Pipeline 改走专用三段链，不显示本组普通手动 Job。
4. 部署 Job 将候选制品放入
   /var/lib/upmctl/ci/releases/<commit>/<pipeline>/upmctl，验证二进制 SHA-256、
   version、gitCommit、platform、capabilities、candidateId 和顶层校验和身份，并生成
   `deployment.json`；dotenv 只保留为诊断信息。
5. 人类点击 cd-real-environment。Job 从同一 Pipeline 下载 `deployment.json`、
   `release-candidate.json` 和 `SHA256SUMS`，严格解析后重新计算 staged binary 摘要并双向核对
   candidateId、版本、commit 和顶层校验和；同名 Pipeline/dotenv 变量不能成为身份权威。绑定
   成功后才只读执行本计划的测试用例并保存完整 artifact。
6. 只有报告为 PASS 且人工审核 Pipeline、制品摘要和快照证据后，Tag Pipeline 的最终
   `gitlab-release` Job 才可写入长期 Package Registry 资产和 GitLab Release；未启动、
   `BLOCKED` 或失败的手动门禁均禁止外部发布。

## 真实测试用例

| ID | 测试 | 通过条件 | 变更 |
| --- | --- | --- | --- |
| CD-001 | 候选制品存在性和权限 | 版本化目录、真实可执行文件、非 symlink | 无 |
| CD-002 | 制品摘要 | 部署前后 SHA-256 一致，dotenv 与报告一致 | 无 |
| CD-003 | 版本绑定 | version 的 commit 等于 CI_COMMIT_SHA，平台为 linux/amd64 | 无 |
| CD-004 | capability 契约 | capabilities 输出为有效 JSON envelope | 无 |
| CD-005 | Deployment Context | workspace 为 MANAGED_VALID，environmentId 与受管状态一致 | 无 |
| CD-006 | Config Validate | 配置存在、完整、安全且 valid | 无 |
| CD-007 | Environment Status | Vagrant、libvirt、Kubernetes 观察完成且健康结论可解释 | 无 |
| CD-008 | VM 观察 | vm list、vm inspect 目标节点成功，节点身份与状态可读 | 无 |
| CD-009 | 日志契约 | 每个请求有 requestId，runtime.jsonl 有 exitCode，报告不含 kubeconfig 内容 | 无 |
| CD-010 | 状态不变 | .upmctl、Vagrant 状态、libvirt 域状态、Kubernetes 节点摘要前后相同 | 无 |
| CD-011 | 安全边界 | 没有 Approval grant/revoke、Apply、Vagrant up/halt/destroy、virsh start/shutdown/destroy 或 kubectl apply/delete/drain | 无 |
| CD-012 | 报告完整性 | validation-report、逐命令 stdout/stderr、依赖、快照和 evidence-sha256 均可下载 | 无 |

CD-010 只比较摘要、UID、名称和状态，不复制 kubeconfig、私钥或 token。CD-011 是硬门禁，
发现任何禁止命令或快照变化即 FAIL。

## 判定和处置

- PASS（退出码 0）：全部测试通过，目标没有变化；可由发布负责人审核后进入候选认证。
- BLOCKED（退出码 3）：依赖缺失、workspace 不可读、Kubernetes API 不可达或环境信任不足；
  修复权限/依赖后重跑，不得改脚本将 BLOCKED 伪装为 PASS。
- FAIL（退出码 1）：制品、CLI、日志契约或快照安全门禁失败；停止流水线，保留 artifact，
  先分析根因，再重建候选制品。

## 默认不属于本只读 CD 流程的测试

environment adopt、Approval grant/revoke、Preflight READY、有效 Apply、VM
start/stop/restart、Vagrant provision/destroy、Kubernetes cordon/drain/delete/add-node、
Addon 安装以及恢复性操作需要人类控制的 TTY、独立维护窗口和可恢复 fixture。它们不能由本
只读 CI/CD Job 自动执行，也不能用底层 Vagrant、virsh 或 kubectl 命令替代 upmctl 真实能力。

如需在后续专用测试窗口中自动化 grant，必须使用单独的、受保护的测试候选制品（`make
build-linux-amd64-test`，`-tags upmctl_test`），设置 `UPMCTL_TEST_AUTO_APPROVAL=1` 和与工作区完全相等的
`UPMCTL_TEST_ENVIRONMENT_ID`，并强制传入私有 `--log-file`。仅可调用
`approval grant --test-auto`；输出、runtime.jsonl、Approval/Plan/Operation journal 和前后快照必须作为
审计 artifact 保存。该例外不适用于生产或普通 release binary，且 Apply 仍需 fresh Preflight、固定能力
边界和显式测试任务授权。

## 交付证据

每次验收至少保存：

- Pipeline ID、commit SHA、候选版本和候选二进制 SHA-256；
- deployment-report、dotenv 和部署目录；
- cd-real-report/cd-report.md；
- coverage/validation-report.md、command-results.tsv、commands/*、runtime.jsonl；
- snapshots/before-*、snapshots/after-*、snapshot-comparison.tsv；
- evidence-sha256.txt 和人工 PASS/BLOCKED/FAIL 结论。

报告模板中必须记录执行人、时间、测试主机、workspace、Runner 用户和是否发生目标变更。
