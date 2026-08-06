# upmctl 发布自动化真实验证记录（2026-08-06）

本记录验证发布后两项改进：固定 Go 工具链，以及 GitLab Release 自动创建/资产挂载。
验证在项目真实 Runner（`192.168.21.95`）完成；没有执行 Vagrant、Kubespray、Apply 或
任何测试环境变更。

## 运行元数据

| 项目 | 结果 |
| --- | --- |
| GitLab 项目 | `upm-ai-dev/kubespray-upm` |
| 验证提交 | `f749af13dc7c4ba9308449be055e73691e6d4b3e` |
| Runner | `upmctl-test`，项目 6，Rocky Linux 9 amd64 |
| Runner Go | `go1.26.5 (Red Hat 1.26.5-1.el9_8)` |
| 仓库固定值 | `upmctl/.go-version=1.26.5`，`toolchain go1.26.5` |

## 1. 分支 CI 验证

Pipeline `28`（`codex/upmctl-vm-start-apply`）的 9 个自动 Job 全部成功：

```text
go-test                  217  success
go-race                  218  success
go-vet                   219  success
cli-contract             220  success
delivery-fixtures        221  success
release-gate-status      222  success
skill-static-contract    223  success
build-linux-amd64        224  success
release-candidate        225  success
```

`deploy-test-artifact` 和 `cd-real-environment` 仍按设计保留为手动 Job，未被本次验证
触发。首次推送曾发现 Rocky Go 版本带发行版后缀，已在 `check-go-toolchain.sh` 中按首个
版本字段校验并保留完整字符串输出；修复后 Pipeline 通过。

## 2. GitLab Release 真实 API 验证

为不修改正式 `upmctl-v0.1.0`，使用临时 Tag
`upmctl-v0.1.0-automation-test` 运行 Pipeline `29`。验证 Job `228` 至 `237` 全部成功，
其中 `release-candidate=236`、`gitlab-release=237`。

GitLab 数据库在清理前确认：

- Release `upmctl v0.1.0-automation-test` 创建成功；
- Release 资产链接为 4 个，均为 `link_type=package`：三个平台 tarball 和 `SHA256SUMS`；
- Generic Package Registry 中 `upmctl/0.1.0-automation-test` 包含 4 个文件；
- 发布器使用 `CI_JOB_TOKEN`，未配置或输出个人 Access Token。

临时 Tag、Release 和 Package 已在验证后删除，并复核为：Tag 不存在、Release 不存在、
Package 数量为 0。正式 `upmctl-v0.1.0` 复核仍为 4 个资产，Release commit 仍为
`850f0b519808adfa4bb9adb8b248f3285fb804b1`，未被修改。

## 3. 结论

两项建议均通过真实 CI/Release API 验证，可用于后续 `upmctl-v<semver>` Tag。正式 Tag
仍必须来自干净提交；Release 自动化只负责校验、长期制品上传和资产挂载，不授予测试环境
变更权限。运维配置与排查步骤见 [`docs/gitlab-ci.md`](../docs/gitlab-ci.md)。
