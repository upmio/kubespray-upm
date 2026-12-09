# .92 宿主机重启与 OpenEBS PVC 持久化验收

2026 年 12 月 9 日（Asia/Shanghai）在 `192.168.21.92` 重建五节点测试集群。两台存储节点各写入一个 PVC，宿主机重启后，测试 Pod 重新挂载原卷。两台节点的 VG、LVM PV、Kubernetes PV/PVC 标识和文件 SHA-256 均与重启前一致。

## 环境与部署

| 项目 | 实测值 |
| --- | --- |
| Kubespray 基线 | `e6431e03b`，部署工作区应用了本次 VG 与 OpenEBS 修复及此前的 Bridge 修复 |
| 集群 | Kubernetes `v1.37.3`，2 台 control-plane、3 个 etcd 成员、3 台 Worker，`k8s-3` 同为 etcd 成员和 Worker |
| 虚拟化 | Vagrant `2.4.9`、vagrant-libvirt `0.12.2`、libvirt `11.10`、QEMU `10.1`、Bento Rocky Linux 9.6 |
| 网络与资源 | Bridge、Cilium，节点地址 `192.168.29.101–105`，共 20 vCPU、90 GiB 内存 |
| 存储 | `k8s-4`、`k8s-5` 各一块 200 GiB qcow2 数据盘，`cache=directsync`，VG `local_vg_dev`，OpenEBS LVM LocalPV Chart `1.9.1` |

保留宿主机 GitLab、Runner、网桥和下载缓存。首次 Ansible 执行在获取容器运行时依赖时中断。恢复下载后复用原五台 VM，运行存储预检并重试 Ansible，最终五台节点的 `failed=0`、`unreachable=0`。在内层工作区的 `vagrant_setup_scripts` 目录运行 `./upm_setup.sh --lvmlocalpv -y`，检查通过后安装 OpenEBS。两个 CSI 节点 Pod 分别在 `k8s-4`、`k8s-5` 上运行。

## 重启与读回

1. 在命名空间 `vg-persistence-retest-20261209` 中为两个节点各申请一个 `lvm-localpv` 的 1 GiB RWO PVC。测试 Pod 分别调度到对应节点，向 `/data` 写入 `marker` 和 1 MiB 的 `payload` 后同步写入，记录 VG、LVM PV、Kubernetes PV/PVC 标识及文件哈希。
2. 在内层部署工作区执行 `vagrant halt`，确认五台来宾均处于 `shut off (shutdown)`，于 13:26:06 请求宿主机重启。宿主机 boot ID 从 `d10209bb-cff2-4b9c-a957-d6cc4d432504` 变为 `49fa05ad-af3b-4f94-b2c5-512a4a8e890d`。
3. 执行 `vagrant up --provider=libvirt --no-parallel --no-provision` 启动原来的五台 VM，随后执行 `vagrant provision --provision-with upm-storage-check`。两组 VG 均通过磁盘签名和归属检查。API `/readyz` 返回 `ok`，五台节点均 `Ready`，OpenEBS 控制器 1/1、CSI 节点 Pod 2/2 就绪。
4. 重启后启动的测试 Pod 挂载原有 PVC，只读取既有文件并计算 SHA-256。宿主机归档的重启前后资源标识和文件哈希逐字节一致。

| 节点 | VG UUID | LVM PV UUID | Kubernetes PVC UID | Kubernetes PV UID |
| --- | --- | --- | --- | --- |
| `k8s-4` | `pnJchs-TM1V-Z750-hj7S-PY2e-QkVL-Fn85YQ` | `mldnnN-84Gs-wwM1-T1eC-ifCa-sUkB-fFK3rk` | `4f712fee-0f54-46d9-b77d-479cf8cbde89` | `02ae8f26-25cc-4f37-8177-e27bea6ae7c9` |
| `k8s-5` | `ZADX4F-DNgw-SwZI-eBFH-yBXM-dTcJ-lOnPcs` | `qlim7z-h47x-coQ0-ziek-iQxU-4ytO-oz0W0Y` | `4170c6e3-3947-41bf-a5e9-c9f3affed92b` | `4cabe187-e16e-4d63-9bb2-59867829e1af` |

两卷的 Kubernetes PV 名称和 CSI `volumeHandle` 均为 `pvc-<PVC UID>`，重启前后相同。

| 节点 | `/data/marker` SHA-256 | `/data/payload` SHA-256 |
| --- | --- | --- |
| `k8s-4` | `06698461878a95e5644efd1bbbd5ccb99af9dbcee868a154eabdc253abe52fc1` | `952497f212c44e4e7988375fe1f02e0ce4b36028d2774daa02e2f8d8b2105d92` |
| `k8s-5` | `2fcebf2c28e39c6266292b5db4f8eed03adb237febbd81704c9fe8ecd7e628f5` | `35e30dc1b510c721eff9503df455c87ce15eaf16ea3d3abef27a8e43e8222e96` |

原始日志在 `.92` 的 `/home/codex/kubespray-vg-persistence-retest/`，包括 `bootstrap.console.log`、`storage-install.console.log` 和 `resume-storage.console.log`。在该目录运行以下只读命令可复核。两个 `cmp` 均以状态码 0 退出，启动 ID 的差异检查以状态码 0 退出。

```bash
cmp evidence/prepare-identities.txt evidence/after-reboot-identities.txt
cmp evidence/prepare-checksums.txt evidence/after-reboot-checksums.txt
test "$(cat evidence/prepare-boot-id)" != "$(cat evidence/after-reboot-boot-id)"
grep -E '^(OPENEBS_INSTALL_RESULT|BEFORE_REBOOT_RESULT|AFTER_REBOOT_RESULT|PASS: host boot)' \
  storage-install.console.log resume-storage.console.log
```

## 独立故障复现

旧部署在 2026 年 12 月 7 日创建并读取过两台来宾的 VG。宿主机重启时，systemd 对两台来宾的 QEMU 进程发出 `SIGKILL`。事后在 qcow2 原始文件中找到 `LABELONE`，对应的 L2 表项和引用计数均为 0，来宾读不到原来的 LVM 元数据。

在 `.92` 上另建独立测试 VM 和 200 GiB qcow2 盘。旧缓存配置下，`pvcreate` 和 `vgcreate` 成功、来宾可读 VG，宿主机仍观测到零次 flush 和空的 qcow2 映射。强制结束该测试 QEMU 后，重新启动同一磁盘便找不到 VG。对照盘在初始化后执行 `sync /dev/sda`，宿主机观察到一次 flush 和映射分配，VG UUID 在同样的进程终止测试后保留。启用 `directsync` 和设备级同步后，另一轮独立测试也保留了原 VG UUID 和 16 MiB 测试 LV 的数据。检查缺失 VG 的测试明确报错退出。

独立测试覆盖 QEMU 被强制终止时的 VG 和测试 LV。五节点整机实测覆盖计划内重启后原节点、原卷的 OpenEBS PVC 读回。

## master 合并验证

在 `master` 的 `cf5dc725e` 上应用独立存储改动。脚本回归通过 57 项，包含 2 control-plane / 3 etcd 时选中正确存储节点、拦截历史节点标签和拦截未执行的预检。CI dispatcher 检查、Kubespray 下载任务集成检查及 Ruby、Bash 语法检查均通过。在 `.92` 使用隔离的临时工作区和原五节点配置执行 `vagrant validate`，退出码为 0。

整机重启实测使用 `e6431e03b` 加修复。基线更新到 `cf5dc725e` 后，Ansible 从 `14.6.0` 更新至 `14.7.0`，cryptography 从 `50.0.2` 更新至 `51.0.0`。该基线的验证覆盖脚本回归和配置加载，整机重建与 PVC 重启验收仍以本记录中的实测版本为准。
