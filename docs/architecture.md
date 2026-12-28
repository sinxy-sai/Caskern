# 从一条 run 命令读懂 Docker 和 Caskern

**为什么容器里显示 PID 1，宿主机上却能看到另一个进程号？为什么停止再启动后，文件还在，换一个容器却找不到？** 这两个问题分别指向 Linux 的进程视图和文件存储。读完本文，你可以用 Caskern 的代码和本机的 `/proc` 验证答案。

本文对应 [Caskern v0.1.0](https://github.com/sinxy-sai/Caskern/tree/v0.1.0)，以 Linux 上常用的 Docker Engine、containerd 和 runc 组合为对照。Windows 用户可以在 WSL2 里完成实验。下文的“宿主机”指运行容器进程的 Linux 环境，在 WSL2 中就是该 Linux 环境。

| 你想弄清什么 | 建议从这里读起 |
| --- | --- |
| 执行 `run` 后谁在工作 | [同一条命令，两条路径](#paths) |
| 镜像、容器、进程之间是什么关系 | [从镜像名到根文件系统](#images) · [写入和删除](#storage) |
| 隔离、限额和启动如何实现 | [进程如何成为 PID 1](#process) · [网络与资源](#limits) |
| 关闭终端后谁管容器 | [后台运行与退出](#lifecycle) · [Windows 和网页入口](#clients) |
| 想边做边学 | [三个离线实验](#labs) · [源码阅读与自测](#review) |

> 只想先试一下，可以在 Windows 发布包目录执行 `.\caskern.exe run --rm caskern/hello`，或在 Linux 发布包目录执行 `sudo ./caskern run --rm caskern/hello`。内置示例不下载镜像。Caskern 需要 Linux root 权限，请只运行可信程序。

<a id="paths"></a>
## 1. 同一条命令，两条路径

先假设两边都能获得同一个 Alpine 镜像。在 Linux 终端里分别执行以下命令。Docker 示例需要可用的 Docker Engine，Caskern 示例只依赖自己的 Linux 可执行文件和所需的内核功能。

```sh
docker run --rm --network none --name lesson alpine:3.21 /bin/sh -c 'echo "pid=$$"'
sudo ./caskern run --rm --name lesson alpine:3.21 /bin/sh -c 'echo "pid=$$"'
```

两次预期都输出 `pid=1`。单引号让宿主 Shell 把 `$$` 原样交给容器里的 `/bin/sh`。Docker 显式选择 `none` 是为了让两边都不依赖外网。**下载镜像时使用的是宿主机的网络，命令开始执行后才使用容器的网络。** 首次拉取需要仓库可达，后面的实验可以完全离线完成。

先记住三种对象。**镜像**保存文件和默认启动配置。**容器**拥有一份配置、一个身份和自己的可写层。**进程**是某次启动时，内核实际调度的程序。容器停止后，进程已经退出，前两种对象仍可存在。这里的 `--rm` 要求程序退出后自动删除容器，所以要观察停止状态时应去掉它。

### Docker Engine 如何分工

下面的箭头表示请求或任务的传递方向，不能用它推断进程的父子关系。虚线表示按需访问的镜像与存储路径。

```mermaid
flowchart TB
    CLI["docker 命令行"] -->|Engine API| D["dockerd · 协调资源"]
    D -->|任务管理| C["containerd · 管理任务"]
    C --> S["shim · 跟踪任务退出"]
    S --> R["runc · 创建和启动"]
    R --> P["Linux 内核中的容器进程"]
    C -.-> I["内容存储与文件系统快照"]
    I -.-> P
    style D fill:#2045f4,color:#fff,stroke:#2045f4
    style P fill:#ffce93,color:#102052,stroke:#ff8d38
```

1. **CLI 和 dockerd**。`docker` 解析参数，通过 Engine API 请求创建和启动容器。长期运行的 `dockerd` 维护容器配置，协调镜像、网络、卷等资源。CLI 退出后，守护进程仍在运行。[Docker Engine 结构](https://docs.docker.com/engine/) · [Engine API](https://docs.docker.com/reference/api/engine/)
2. **containerd**。把一次运行视为任务（task），管理任务的创建、启动和停止。使用 containerd 镜像存储时，它还管理按内容摘要保存的数据和文件系统快照。[Docker 运行时说明](https://docs.docker.com/engine/daemon/alternative-runtimes/) · [containerd 内容流转](https://github.com/containerd/containerd/blob/main/docs/content-flow.md)
3. **shim 和 runc**。常见的 `containerd-shim-runc-v2` 接收任务请求，按需调用 `runc`。runc 读取运行配置和根文件系统，在 Linux 上创建、启动容器进程。启动操作完成后，runc 可以退出，shim 继续处理任务通信和退出事件。shim 与容器的数量关系取决于实现。[containerd Runtime v2](https://github.com/containerd/containerd/blob/main/docs/runtime-v2.md) · [runc](https://github.com/opencontainers/runc)
4. **内核**。程序运行后，内核直接调度它，处理文件读写、内存分配和网络请求。应用每次调用 `read()` 都无须经过上述管理组件。

`docker build` 走另一条路径。常见流程中 Buildx 提交构建请求，BuildKit 执行 Dockerfile 中的步骤、复用缓存并导出结果。`docker run` 直接使用已有镜像，默认在本地缺失时拉取。Caskern 当前消费现有镜像或导入的根文件系统，不提供 Dockerfile 构建器。[Docker Build 工作原理](https://docs.docker.com/build/concepts/overview/) · [docker run 的拉取策略](https://docs.docker.com/reference/cli/docker/container/run/)

### Caskern 如何分工

`caskern` 把多个角色编译进同一个 Go 程序。命令行和网页服务直接调用 `Engine` 的方法，启动容器时再用 `/proc/self/exe` 运行自身，分别进入监控和初始化分支。一个二进制文件可以对应多个进程。

```mermaid
flowchart TB
    CLI["caskern run"] --> E["Engine.Run · 创建容器"]
    UI["本地网页 → POST /api/run"] --> E
    E -.-> F["镜像、配置和可写层"]
    E -->|launch| M["__monitor · 容器外监控"]
    M -->|带命名空间标志创建子进程| I["__init · 容器内 PID 1"]
    I -->|exec 替换程序，保留 PID| A["应用 · 仍是 PID 1"]
    M -.-> L["output.log 和退出状态"]
    style E fill:#2045f4,color:#fff,stroke:#2045f4
    style A fill:#ffce93,color:#102052,stroke:#ff8d38
```

| 职责 | Docker 常见实现 | Caskern v0.1.0 | 对使用者的影响 |
| --- | --- | --- | --- |
| 接收操作 | CLI → Engine API → dockerd | CLI 或本地 HTTP 处理函数 → Go 方法 | 命令行不需要先启动网页服务，也不能连接 Docker 客户端 |
| 保存镜像 | 内容存储和快照，或经典存储驱动 | 每个规范化镜像名对应一份展开的 `rootfs` | 同一镜像的多个容器共享底层文件，不同标签可能重复占用空间 |
| 启动与监控 | containerd、shim、OCI 运行时 | 每个运行实例有一个 `__monitor`，其子进程先执行 `__init` | 只需部署一个程序，但监控进程的存活仍很重要 |
| 网络与持久数据 | 网络驱动、端口发布、卷、绑定挂载 | 独立网络命名空间、容器专属可写层 | 默认没有外网，删除容器会丢掉层内写入 |
| 限额与权限 | 多类资源控制，支持 seccomp 和 rootless 等配置 | 可选内存与任务数限制，清理 capabilities，启用 `no_new_privs` | 适合单机学习和可信工作负载 |

**职责相似不代表接口兼容。** OCI（Open Container Initiative）的镜像规范描述如何分发文件和元数据，运行时规范描述如何启动进程。Caskern 能读取部分 OCI 镜像，自己的 `config.json` 则是项目的状态记录，不能直接当成 runc 的运行配置。它还没有实现 Docker Engine API 或 containerd shim 协议。[OCI 镜像清单](https://github.com/opencontainers/image-spec/blob/main/manifest.md) · [OCI 运行时包](https://github.com/opencontainers/runtime-spec/blob/main/bundle.md)

<a id="images"></a>
## 2. 从镜像名到根文件系统

### 镜像名如何变成文件

以 `alpine:3.21` 为例。`alpine` 是简写，`3.21` 是标签。标签可以被仓库重新指向另一份内容。摘要（digest）标识具体内容。多平台标签可能先指向索引，再由索引选出当前平台的清单。

```text
docker.io/library/alpine:3.21
└── 镜像索引（单平台镜像可以直接返回清单）
    ├── linux/arm64 的清单
    └── linux/amd64 的清单  ← 假设本机是 x86_64
        ├── 配置 JSON       → Entrypoint、Cmd、Env、WorkingDir、User
        └── 有序的文件层    → 对空目录依次应用变更，得到 rootfs
```

沿着 [`install`](../internal/engine/store_linux.go#L170) 和 [`registry.Pull`](../internal/registry/registry.go#L205) 读代码，可以按以下顺序跟踪一次下载。

1. [`Normalize`](../internal/registry/registry.go#L34) 补全缺省标签 `latest`。引擎先查本地记录，命中后直接返回。**即使显式运行 `caskern pull`，本版也会复用本地同名镜像。** 需要改用新版时，优先选择不同的明确标签。删除旧镜像前，先确认没有容器依赖它。
2. 如果本地没有，客户端向 Docker Hub 或 GHCR 申请匿名拉取令牌，向 `/v2/<仓库>/manifests/<标签或摘要>` 请求索引或清单。[`resolve`](../internal/registry/registry.go#L171) 按 `linux` 和 `runtime.GOARCH` 选择平台。
3. [`fetch`](../internal/registry/registry.go#L141) 边读边计算 SHA-256。按摘要请求的对象与预期摘要比较，按标签请求时若响应给出 `Docker-Content-Digest`，也会比较。摘要能发现内容与引用不符，仍需自己判断发布者是否可信。
4. [`download`](../internal/registry/registry.go#L214) 先读配置，再逐层下载、校验、应用并删除临时层文件。全部成功后才把暂存目录改名为正式镜像目录。中断时尚未完成的目录不会成为可用镜像。

协议细节见 [OCI 分发规范](https://github.com/opencontainers/distribution-spec/blob/main/spec.md)。本版支持公开仓库中的 OCI 与 Docker schema 2 镜像，接受普通 tar 和 gzip 层。私有仓库登录、zstd 层和按 `name@sha256:…` 输入引用尚未支持。

### 三种容易混淆的标识

| 在哪里看到 | Caskern 如何生成 | 能回答的问题 |
| --- | --- | --- |
| `images` 中的 12 位 IMAGE ID | 随机生成 6 字节并转成十六进制 | 这是本地安装的哪份镜像记录 |
| `images/<目录名>` | 对规范化后的镜像**名称**计算 SHA-256 | 应该去哪个目录找这个名字 |
| `pull` 输出的摘要 | 远端镜像取所选平台的清单摘要，导入镜像取归档摘要，内置示例取可执行文件摘要 | 这份具体内容是什么 |

[存储代码](../internal/engine/store_linux.go#L98) 还为容器单独生成 ID。删掉再创建同名容器时，名称可以一样，身份会改变。

### 为什么内置镜像能离线运行

首次初始化数据目录时，[`Open`](../internal/engine/store_linux.go#L61) 准备 `caskern/hello:latest`。安装分支把当前 Linux 可执行文件复制为根文件系统里的 `/hello`，将其设为 `Entrypoint`。[`main`](../cmd/caskern/main_linux.go#L47) 看到 `os.Args[0] == "/hello"` 就执行 `demo()`。发布版关闭了 CGO，示例可以直接启动，镜像里无需预装 Shell。

`import` 是第三条路径。它读取本地 rootfs 归档，计算归档摘要，解包后把默认命令设为 `/bin/sh`。如果归档不含 Shell，就要指定其中实际存在的程序。[`docker export`](https://docs.docker.com/reference/cli/docker/container/export/) 导出的根文件系统适合这种输入，[`docker save`](https://docs.docker.com/reference/cli/docker/image/save/) 保存的镜像包还包含分层和清单结构，不能直接交给本版 `import`。

<a id="storage"></a>
## 3. 写入和删除发生在哪一层

### 拉取时处理镜像层

假设第一层写入 `/etc/a` 和 `/etc/b`，第二层写入 `/etc/c`，还带有删除标记 `/etc/.wh.a`。应用两层后，`/etc` 里应剩下 `b` 和 `c`。删除标记称为 **whiteout**，它让上层能表达“移除下层的文件”。

还有一种目录标记 `.wh..wh..opq`，表示隐藏这个目录从下层继承的内容。若第二层先列出 `etc/c`，随后才出现 `etc/.wh..wh..opq`，按 tar 顺序直接清空目录就会误删刚写入的 `c`。因此 [`budget.apply`](../internal/engine/layer_linux.go#L69) 扫描两次，先清理下层条目，再写入本层文件。`os.Root` 限制解包路径，程序还会检查路径、条目数量和累计文件大小。[OCI 层格式](https://github.com/opencontainers/image-spec/blob/main/layer.md) · [对应测试](../internal/engine/layer_linux_test.go)

Docker Engine 29.0 及以后全新安装默认使用 containerd 镜像存储，旧版升级的环境可能继续使用 `overlay2` 等经典驱动。采用 containerd 存储时，压缩内容和展开后的快照分开管理，可以复用已有内容。Caskern 选择先把每个镜像的所有变更合到一棵目录树里。这使运行时只需一个镜像下层，代价是失去了跨镜像的逐层复用。[Docker 镜像存储说明](https://docs.docker.com/engine/storage/containerd/)

### 运行时处理容器写入

[`enter`](../internal/engine/init_linux.go#L33) 给每个容器单独挂载 OverlayFS。以下是两个容器从同一镜像启动时的结构。

```mermaid
flowchart TB
    A["A 的可写层 upperdir"] --> MA["A 的根目录 merged"]
    B["共享镜像 lowerdir"] --> MA
    B --> MB["B 的根目录 merged"]
    C["B 的可写层 upperdir"] --> MB
    style B fill:#2045f4,color:#fff,stroke:#2045f4
    style A fill:#ffce93,color:#102052,stroke:#ff8d38
    style C fill:#ffce93,color:#102052,stroke:#ff8d38
```

- **读取**。先看本容器的 `upperdir`，未被覆盖或隐藏的文件来自 `lowerdir`。
- **修改**。若 A 以写方式打开只存在于下层的普通文件，OverlayFS 通常先将它复制到 A 的上层，再在副本上写入。这叫 `copy_up`。哪怕只改一行，也可能产生整份文件的复制成本。
- **新建与删除**。新文件直接写进上层。删除只存在于下层的文件时，内核会在上层记录隐藏标记。B 仍能读取原文件。这里使用内核的 OverlayFS 表示，和镜像 tar 里的 `.wh.*` 标记处于不同阶段。
- **停止与清理**。挂载视图随挂载命名空间释放，磁盘上的 `upper` 保留。`start` 重新挂载同一份上层，`rm` 删除容器目录。Docker 的卷可以独立于容器保存数据，Caskern v0.1.0 暂无卷或绑定挂载。

`workdir` 是内核用于完成上层文件操作的工作目录，必须与 `upperdir` 在同一文件系统。`merged` 是挂载点，宿主机直接列出磁盘上的同名目录可能只看到空目录，因为那次挂载发生在容器自己的挂载命名空间里。[Linux OverlayFS 文档](https://docs.kernel.org/filesystems/overlayfs.html) · [Docker 卷](https://docs.docker.com/engine/storage/volumes/)

<a id="process"></a>
## 4. 一个普通进程如何成为容器里的 PID 1

### 先把参数拼对

[`Engine.Run`](../internal/engine/process_linux.go#L34) 检查容器名、资源参数和环境变量，然后准备镜像。命令行中，镜像名前面的参数属于 Caskern，镜像名后面的参数属于要运行的程序。简化后的 Go 逻辑如下。

```go
args := o.Args
if len(args) == 0 {
    args = im.Config.Cmd
}
command := append(append([]string(nil), im.Config.Entrypoint...), args...)
```

假设 `Entrypoint` 是 `["/app"]`，`Cmd` 是 `["serve", "8080"]`。只写镜像名会运行 `/app serve 8080`，在镜像名后加 `version` 会运行 `/app version`。把 `/app version` 整段再传一遍，程序收到的就会是 `/app /app version`。这解释了为什么示例写成 `caskern run caskern/hello --watch`。可对照 [Dockerfile 的 ENTRYPOINT 与 CMD](https://docs.docker.com/reference/dockerfile/#understand-how-cmd-and-entrypoint-interact)。

`Engine.Run` 在锁内创建容器目录并写入 `created` 记录。[`launch`](../internal/engine/process_linux.go#L108) 启动监控进程，后者通过 `exec.Command` 和 `SysProcAttr.Cloneflags` 创建初始化子进程。此时宿主机仍能看到它，子进程却有一组新的内核视图。

| 命名空间 | Caskern 设置的标志 | 具体分离什么 |
| --- | --- | --- |
| PID | `CLONE_NEWPID` | 进程号。新空间的第一个进程看到自己是 PID 1 |
| UTS | `CLONE_NEWUTS` | 主机名。`Sethostname` 把容器名设置为该空间的主机名 |
| Mount | `CLONE_NEWNS` | 挂载表。容器可以自行挂载根目录和 `/proc` |
| IPC | `CLONE_NEWIPC` | System V IPC 对象和 POSIX 消息队列 |
| Network | `CLONE_NEWNET` | 网络设备、路由、端口等网络资源 |
| Cgroup | `CLONE_NEWCGROUP` | cgroup 路径的可见视图。本版仅在指定资源限制时创建 |

[Linux 命名空间总览](https://man7.org/linux/man-pages/man7/namespaces.7.html) 中还列出了用户命名空间。Caskern 没有设置 `CLONE_NEWUSER`，因此不能把容器内的 UID 0 理解成映射到了普通宿主用户。

### 接着换根目录和程序

在 [`Init` 与 `enter`](../internal/engine/init_linux.go#L19) 里，可以依次找到这些操作。

1. `runtime.LockOSThread()` 让负责初始化的 Go 协程留在同一条操作系统线程上。`Init` 还检查自己的 PID 必须为 1。
2. 用 `MS_REC | MS_PRIVATE` 递归调整挂载传播，避免这里的挂载操作向外传播。然后在 `merged` 挂载 OverlayFS。
3. 切换到 `merged`，调用 `pivot_root(".", ".")` 将新挂载设为根，分离旧根，再进入新的 `/`。挂载命名空间决定“哪些挂载可见”，换根决定“绝对路径从哪里开始”。[pivot_root 手册](https://man7.org/linux/man-pages/man2/pivot_root.2.html)
4. [`mountSystem`](../internal/engine/init_linux.go#L111) 重新挂载只读 `/proc`，让进程列表匹配新的 PID 命名空间。`/sys` 使用空的只读 tmpfs，`/dev` 使用私有 tmpfs，并创建 `null`、`zero`、`urandom` 等设备和独立的 `/dev/shm`。
5. 清除继承的环境，设置基础变量，依次应用镜像的 `Env` 和用户的 `-e`，再设置 `HOSTNAME`。根据镜像配置切换工作目录和身份，收紧权限，查找程序。
6. `unix.Exec` 用目标程序替换当前进程的程序映像，PID 保持不变。因此 `__init` 和应用是同一个 PID 的两个阶段。`__monitor` 始终在容器外。[execve 手册](https://man7.org/linux/man-pages/man2/execve.2.html)

**PID 1 还有额外责任。** 它会接收被重新托管的孤儿进程，需要回收退出的子进程。内核对该进程的信号处理也有特殊规则。应用如果从不处理 `SIGTERM`，优雅停止可能失败。PID 1 退出后，内核会终止该命名空间内剩余的进程。Caskern 没有额外插入一个常驻的容器内 init。[PID 命名空间手册](https://man7.org/linux/man-pages/man7/pid_namespaces.7.html)

<a id="limits"></a>
## 5. 网络、资源和权限分别解决什么问题

### 为什么能拉取镜像，却不能在容器内联网

在常见的 Linux Docker bridge 模式下，容器拥有自己的网络命名空间。一对虚拟以太网设备（veth）连接容器和宿主机上的网桥。宿主侧配置地址、路由和防火墙规则，常用 NAT 模式下还会对外发流量做地址转换。发布端口时，例如 `-p 127.0.0.1:8080:80`，访问宿主机回环地址的 8080 端口会转到容器的 80 端口。[Docker 网桥](https://docs.docker.com/engine/network/drivers/bridge/) · [veth](https://man7.org/linux/man-pages/man4/veth.4.html) · [端口发布](https://docs.docker.com/engine/network/port-publishing/)

Caskern 创建了独立网络命名空间，但没有接入 veth、网桥、默认路由、DNS 或端口发布。开头的 [Docker `none` 模式](https://docs.docker.com/engine/network/drivers/none/) 会保留已启用的回环接口，Caskern 则没有主动启用它。宿主侧可以完成 `pull`，随后容器内的包管理器却可能连不上软件源。网页控制台运行在宿主侧，控制台的 7331 端口和容器网络是两件独立的事。

### 谁真正执行内存和任务数限制

Linux 用 **cgroup** 给一组任务计量并施加限制。`CLONE_NEWCGROUP` 影响进程看到的路径，真正生效的限额来自控制器文件。以 `--memory 64 --pids-limit 32` 为例，[`configureLimits`](../internal/engine/process_linux.go#L353) 执行以下操作。

| 步骤 | 代码对应的动作 | 内核中的结果 |
| --- | --- | --- |
| 创建分组 | 在 `/sys/fs/cgroup` 下新建本次启动专用的目录 | 获得一个 cgroup v2 子组 |
| 写入限制 | `memory.max = 67108864`，`pids.max = 32` | 内存上限为 64 MiB，任务数上限为 32，线程也计数 |
| 放入进程 | 打开该目录，设置 `UseCgroupFD` 和 `CgroupFD` | 创建初始化进程时就把它放进目标组，后代通常继承该归属 |
| 退出清理 | 监控进程关闭描述符并尝试移除分组 | 下次启动会按保存的配置重新创建分组 |

两个参数都省略时，本版不创建额外的 cgroup，进程仍受上级分组约束。若主机未启用或未授权对应控制器，显式请求会报错。Go 程序本身也会使用多条线程，过小的 `pids.max` 可能让初始化直接失败。Docker 还提供 CPU 配额等更多设置。[cgroup v2 内核文档](https://docs.kernel.org/admin-guide/cgroup-v2.html) · [Docker 资源控制](https://docs.docker.com/engine/containers/resource_constraints/)

### 限制权限与限制资源有什么不同

[`restrict`](../internal/engine/init_linux.go#L201) 解析镜像用户和组，启用 `no_new_privs`，收紧 capability 边界集，清理附加组，设置 GID 和 UID，最后清空能力集。Linux capabilities 把一部分特权拆成可分别授予的权限。`no_new_privs` 限制通过后续 `execve` 获得额外特权，例如通过可执行文件的 setuid 位。[内核说明](https://docs.kernel.org/userspace-api/no_new_privs.html)

Docker 通常还启用默认 [seccomp 配置](https://docs.docker.com/engine/security/seccomp/) 来过滤系统调用，也提供可选的 [rootless 模式](https://docs.docker.com/engine/security/rootless/)。Caskern v0.1.0 需要 Linux root，没有安装同等的系统调用过滤策略，也没有用户命名空间映射。容器共享宿主内核，**请把本项目用于可信程序和本地教学**。不要把网页控制台或其带令牌的链接分享给别人。

<a id="lifecycle"></a>
## 6. 终端返回之后，谁负责容器

### 后台启动为何要等两次确认

`run -d` 如果只等到创建子进程就报告成功，就可能漏掉后续挂载失败、工作目录不存在和命令不可执行等错误。为此，[`launch`](../internal/engine/process_linux.go#L108) 与 [`Monitor`](../internal/engine/process_linux.go#L253) 各创建一条管道。下面只画正常启动路径。

```mermaid
sequenceDiagram
    participant C as CLI 或网页服务
    participant M as 宿主监控进程
    participant I as 容器内 PID 1
    C->>M: 启动 __monitor，等待管道 A
    M->>I: 启动 __init，等待管道 B
    I->>I: 挂载、换根、设置权限
    I-->>M: 在管道 B 写入 exec 标记
    I->>I: exec 成功，内核关闭管道 B 的写端
    M->>M: 读到标记和 EOF，保存 running
    M-->>C: 在管道 A 回复 ok
    Note over C,M: 后台调用返回，监控进程继续等待
    I-->>M: 应用退出
    M->>M: 保存退出码或按 --rm 清理
```

初始化进程把管道 B 的描述符标为 `close-on-exec`。若 `exec` 调用返回错误，初始化代码会再写入错误文本。监控端要求收到恰好一个 `exec\n` 标记再结束读取，空消息或附加错误都算失败。这个确认只覆盖启动交接，应用仍可能立刻退出，服务也可能还没准备好接收请求。

监控进程用 `Setsid` 创建新会话。后台 CLI 可以退出，`__monitor` 仍会收集输出并等待子进程。反过来，初始化子进程设置了 `Pdeathsig: SIGKILL`，监控者异常消失会影响容器。理解这一点，就能区分“关掉网页”和“杀掉监控进程”的后果。

### 一份容器记录经历什么

| 命令或事件 | 实际动作 | 还剩什么 |
| --- | --- | --- |
| `run` | 新建目录和 ID，写入 `created`，启动确认后保存 `running` | 镜像、配置、可写层、日志和进程 |
| 程序自行退出 | 监控进程等待并记录结束时间和退出码，状态为 `exited` | 默认保留配置、可写层和日志 |
| `stop` | 默认先发 `SIGTERM`，最多等 3 秒，再按需发 `SIGKILL` | 走同一套退出处理。`-t` 可更改等待秒数 |
| `start` | 沿用容器 ID、命令、环境和可写层，启动新的进程 | 原文件仍在，PID 和启动时间可能变化，内存状态不会恢复 |
| `rm` 或 `run --rm` 结束 | 删除停止容器的目录 | 镜像仍在，容器可写层与日志一起删除 |
| `rmi` | 检查是否仍被任何容器引用，再移除镜像目录 | 只要有引用，即使容器已停止也会拒绝删除 |

Docker 的 [停止命令](https://docs.docker.com/reference/cli/docker/container/stop/) 也有优雅停止和超时强制终止两个阶段，并允许镜像或运行参数指定停止信号。Caskern 当前固定先发 `SIGTERM`。应用正常调用 `exit(23)` 时，前台 CLI 返回 23。若内核报告进程因信号结束，监控进程记录 `128 + 信号编号`。例如 137 可能来自 `SIGKILL`，仅凭这个数字无法确定原因是内存不足还是人工强制停止。

### 没有统一守护进程，如何识别存活的容器

[`store_linux.go`](../internal/engine/store_linux.go#L104) 用 `flock` 协调多个 CLI 和网页服务的关键读写，并通过“临时文件写完再改名”更新配置。默认目录结构如下。

```text
/var/lib/caskern/
├── lock
├── images/<规范化镜像名的哈希>/
│   ├── config.json
│   └── rootfs/
└── containers/<容器名>/
    ├── config.json
    ├── output.log
    ├── upper/
    ├── work/
    └── merged/
```

- `ps` 与 `inspect` 会读配置，还会用 Linux 启动 ID 和 `/proc/<PID>/stat` 中的进程启动时间核对身份。旧记录写着 `running` 但进程已经消失时，查询结果会显示 `exited`，并标记缺少退出记录。这条查询路径不会编造退出码。
- [`Stop`](../internal/engine/process_linux.go#L195) 打开指向具体进程的 pidfd，再核对进程身份，最后通过该描述符发送信号。这减少了旧 PID 被新进程复用时误发信号的风险。[pidfd_send_signal 手册](https://man7.org/linux/man-pages/man2/pidfd_send_signal.2.html)
- [`output.Write`](../internal/engine/process_linux.go#L241) 把标准输出和错误合并写入 `output.log`。即将超过 8 MiB 时会截断重写，网页每次只取最近 128 KiB。重启后看到旧输出，可能是同一文件的历史记录。Docker 则支持配置多种[日志驱动](https://docs.docker.com/engine/logging/configure/)。

<a id="clients"></a>
## 7. Windows 和网页怎样复用同一套引擎

**Windows 入口。** [`prepare` 和 `launch`](../cmd/caskern/main_windows.go#L63) 读取内嵌的 Linux amd64 程序，计算解压后的摘要，通过 `wsl.exe` 在所选发行版的 `/var/lib/caskern/bin` 准备并校验程序。随后在该发行版内以 root 运行。切换 `CASKERN_DISTRO` 可能看见另一套镜像和容器，因为数据在各自的 Linux 文件系统里。Docker Desktop 也可使用 [WSL2 后端](https://docs.docker.com/desktop/features/wsl/)，两者的引擎、数据目录和 API 相互独立。

**网页入口。** [`Serve`](../internal/dashboard/server_linux.go#L24) 只监听 `127.0.0.1`，从 Go 二进制内提供页面。浏览器脚本从 URL 的 `#` 片段获取临时令牌，请求 API 时通过 `Authorization` 头携带。服务端检查 Host、提供的 Origin 和令牌。`GET /api/state` 调用 `Snapshot` 并隐藏环境变量等字段，`POST /api/run` 强制后台运行并调用同一份 `Engine.Run`。命令行 `inspect` 和磁盘上的配置仍包含传入的环境变量，命令参数和日志也可能泄露敏感信息。

<a id="labs"></a>
## 8. 三个离线实验

这些实验适用于 **Ubuntu 或 Ubuntu WSL2 的 Bash**。只使用发布版 Linux 程序和本机可信的 `/bin/sh`、`/bin/cat` 及其动态库。无需安装 Docker，也不需要访问镜像仓库。

先进入解压后的 Linux 发布包目录，确认 `./caskern` 可执行。如果从仓库源码构建，可按 [README 的构建步骤](../README.md#开发与验证) 生成程序后进入 `dist`。Windows 用户也可以在 WSL2 中使用对应架构的 Linux 发布包。不要在 PowerShell 中直接粘贴 Bash 代码。

**按顺序在同一个终端执行**，每段先猜结果再看输出。以下函数把所有容器操作放到新建的实验目录。最后一段只清理本次实验。

```bash
bin=$(realpath ./caskern)
"$bin" version
lab=$(sudo mktemp -d /var/tmp/caskern-learn.XXXXXXXX)
ck() {
  sudo env CASKERN_HOME="${lab:?}" "$bin" "$@"
}
ck images
```

### 实验一 · 一个进程为什么有两个 PID

```bash
ck run -d --name observer caskern/hello --watch
ck ps
ck logs observer
pid=$(ck inspect observer | sed -n 's/.*"pid": \([0-9]*\).*/\1/p')
echo "Linux 宿主 PID = $pid"
sudo grep -E '^(NSpid|CapEff|NoNewPrivs):' "/proc/$pid/status"
sudo readlink "/proc/$$/ns/pid" "/proc/$pid/ns/pid"
ck pull caskern/hello
ck images
```

下面是一次 WSL2 实验的部分输出。宿主 PID 和命名空间编号每次都可能不同。

```text
Host: observer  PID: 1  Platform: linux/amd64
Linux 宿主 PID = 1817755
NSpid:       1817755  1
CapEff:      0000000000000000
NoNewPrivs:  1
pid:[4026532223]
pid:[4026532295]
```

**同一个进程，在外层叫 1817755，在内层叫 1。** `NSpid` 一行从外到内列出这些编号。最后两行的 `pid:[…]` 标识命名空间，可以看出宿主 Shell 和容器进程处在不同的 PID 命名空间。若第一遍日志为空，稍后再执行 `ck logs observer`，启动交接有可能早于第一条日志。

`CapEff` 应为全零，`NoNewPrivs` 应为 1。再比较两次 `images` 的 IMAGE ID，可以看到同名 `pull` 复用了最初的示例镜像。试着预测下一段里，停止后能否继续读取日志。

```bash
ck stop observer
ck ps -a
ck logs observer
ck inspect observer | grep -E '"(id|status|exitCode)"'
ck start observer
ck inspect observer | grep -E '"(id|pid|status)"'
ck stop observer
ck rm observer
```

容器 ID 保持不变，重启获得新的运行实例。示例的 `--watch` 分支注册了终止信号处理函数，正常停止时会打印 `Stopped.`。删除容器后，原来的日志文件也随之删除。

### 实验二 · 谁改了文件，谁还能读到原文

先用本机工具组装一份小型根文件系统。`ldd` 用来列出两个可信系统程序所依赖的动态库，`tar -h` 让归档包含符号链接指向的实际文件。额外放一份写有 `base` 的 `/note`，用它观察第一次写入的效果。

```bash
seed=$(mktemp -d)
printf 'base\n' > "$seed/note"
files=(bin/sh bin/cat)
while read -r file
do
  files+=("${file#/}")
done < <(ldd /bin/sh /bin/cat | awk '/=> \// {print $3} /^[[:space:]]*\// && !/:$/ {print $1}' | sort -u)
tar -chf - -C / "${files[@]}" -C "$seed" note | ck import - lab/shell:1
rm -- "$seed/note"
rmdir -- "$seed"
```

让容器 A 追加一行，容器 B 从同一镜像读取，然后重启 A。注意 `start` 在后台运行，需要等它退出再读最后的文件。

```bash
ck run --name writer -e VALUE=A lab/shell:1 /bin/sh -c 'echo "$VALUE" >> /note && cat /note'
ck run --rm lab/shell:1 /bin/cat /note
ck start writer
for attempt in {1..50}
do
  if ck inspect writer | grep -q '"exitCode": 0'
  then
    break
  fi
  sleep 0.1
done
sudo cat "$lab/containers/writer/upper/note"
ck logs writer
ck rm writer
```

| 观察点 | 预期逐行输出 | 原因 |
| --- | --- | --- |
| A 第一次运行 | `base`、`A` | 下层文件被复制到 A 的上层，随后追加一行 |
| B 读取同一路径 | `base` | B 的上层没有覆盖这份文件 |
| A 重启后的 `upper/note` | `base`、`A`、`A` | `start` 复用了原有上层，又执行了一遍相同命令 |
| `ck logs writer` | `base`、`A`、`base`、`A`、`A` | 日志累计了两次运行的输出，文件本身只有三行 |

### 实验三 · 从宿主机验证内核限额和退出码

以下代码在系统已经向下级分组开放 `memory` 和 `pids` 控制器时运行限额实验。它不修改主机的控制器开关。

```bash
if grep -qw memory /sys/fs/cgroup/cgroup.subtree_control &&
   grep -qw pids /sys/fs/cgroup/cgroup.subtree_control
then
  ck run -d --name capped --memory 64 --pids-limit 32 caskern/hello --watch
  pid=$(ck inspect capped | sed -n 's/.*"pid": \([0-9]*\).*/\1/p')
  group=$(sudo awk -F: '$1 == "0" {print $3}' "/proc/$pid/cgroup")
  sudo cat "/sys/fs/cgroup$group/memory.max" "/sys/fs/cgroup$group/pids.max"
  ck stop capped
  ck rm capped
else
  echo '跳过限额实验，当前主机未同时开放这两个控制器'
fi
```

预期读到 `67108864` 和 `32`。这里直接读取内核的控制器文件，比查看命令行参数更能说明限制已经生效。接着让一个程序主动以 23 退出，比较 CLI、配置和日志中的结果。

```bash
code=0
ck run --name result lab/shell:1 /bin/sh -c 'echo finished >&2; exit 23' || code=$?
echo "CLI 返回 $code"
ck inspect result | grep -E '"(status|exitCode)"'
ck logs result
ck rm result
```

前台和 `inspect` 都应显示退出码 23，`logs` 中仍能读到写入标准错误的 `finished`。应用成功启动和应用成功完成是两件事。

### 清理实验数据

确认 `ck ps -a` 只显示表头后再清理。若中途停止实验，先用 `ck stop 名称` 和 `ck rm 名称` 清理本次创建的容器。下面用 `rmdir` 删除空目录，若还有未清理的文件它会拒绝删除。

```bash
ck ps -a
ck rmi lab/shell:1
ck rmi caskern/hello
if [[ $lab == /var/tmp/caskern-learn.???????? ]]
then
  sudo rm -f -- "$lab/lock" "$lab/.initialized"
  sudo rmdir -- "$lab/containers" "$lab/images" "$lab"
fi
unset -f ck
unset lab bin pid group seed files code
```

<a id="review"></a>
## 9. 源码阅读与自测

第一次读源码时，建议从可观察的结果倒推到实现。以下链接指向本仓库的具体函数。

| 问题 | 先读 | 再追到 |
| --- | --- | --- |
| 谁把 `run -d` 变成后台容器 | [`cli`](../cmd/caskern/main_linux.go#L92) | [`Run`](../internal/engine/process_linux.go#L34) → [`launch`](../internal/engine/process_linux.go#L108) |
| 为什么容器里只有自己的程序 | [`Monitor`](../internal/engine/process_linux.go#L253) | [`enter`](../internal/engine/init_linux.go#L33) → [`mountSystem`](../internal/engine/init_linux.go#L111) |
| 为什么镜像文件没有被直接改写 | [`install`](../internal/engine/store_linux.go#L170) | [`apply`](../internal/engine/layer_linux.go#L69) → [OverlayFS 挂载](../internal/engine/init_linux.go#L58) |
| 程序已退出，网页从哪里获取状态 | [`Snapshot`](../internal/engine/store_linux.go#L299) | [`containers`](../internal/engine/store_linux.go#L282) → [`processKey`](../internal/engine/process_linux.go#L176) |
| 为什么镜像删不掉 | [`RemoveImage`](../internal/engine/store_linux.go#L388) | 对比 [`Remove`](../internal/engine/store_linux.go#L373) 对运行状态的检查 |
| 怎样验证失败路径 | [镜像仓库测试](../internal/registry/registry_test.go) | [解包测试](../internal/engine/layer_linux_test.go) · [控制台边界测试](../internal/dashboard/server_linux_test.go) · [端到端脚本](../scripts/smoke.sh) |

<details>
<summary>自测一 · 同一镜像启动两个容器，进程能否同时都是 PID 1？</summary>

可以。它们属于不同的 PID 命名空间，宿主机看到的是两个不同的 PID。回看实验一的 `NSpid` 和 `ns/pid`，一个描述进程号层次，另一个标识命名空间。

</details>

<details>
<summary>自测二 · 程序只打印一行就退出，为什么 ps 看不到它？</summary>

`ps` 默认只列运行中的容器。用 `ps -a`、`inspect` 和 `logs` 查看已停止容器。若启动时用了 `--rm`，记录和日志也会被清理。调试时先去掉这个参数。

</details>

<details>
<summary>自测三 · 把网络命名空间创建成功，为什么还不能从浏览器访问容器内服务？</summary>

新的网络命名空间只提供独立的网络视图。还需配置接口、地址、路由以及按需设置的端口转发和防火墙规则。Caskern 目前没有接入这些设施。能访问宿主侧的网页控制台，只说明控制台本身在监听。

</details>

<details>
<summary>自测四 · 停止容器以后为什么还不能删除镜像？</summary>

`start` 需要原来的镜像下层和容器上层。只要容器记录还在，即使没有运行中的进程，镜像仍被引用。先确认容器里的写入可以丢弃，再依次使用 `rm` 和 `rmi`。

</details>

[回到项目首页](../README.md) · [查看 v0.1.0 上的测试结果](https://github.com/sinxy-sai/Caskern/actions/runs/52271660654)
