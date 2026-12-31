# FeatherGate 开发与测试

[项目首页](../README.md) · [部署指南](deploy.md) · [性能基准](benchmarks.md)

从源码根目录执行命令。控制台使用 Vue 和 TypeScript，网关使用 Go 与 SQLite。只使用编译好的控制台时可跳过前端构建。Windows 使用 PowerShell 7，Linux 和 WSL 中将 `npm.cmd` 换成 `npm`。

| 目录 | 职责 |
| --- | --- |
| [cmd/feathergate](../cmd/feathergate) | FeatherGate 命令行入口 |
| [cmd/gateway](../cmd/gateway) | 兼容原有构建命令的入口 |
| [internal/gatewaycmd](../internal/gatewaycmd) | 两个入口共用的启动、账号初始化、备份和恢复逻辑 |
| [internal/app](../internal/app) | 管理 API、路由、上游协议、SQLite 和请求日志 |
| [internal/admission](../internal/admission) | 内存压力采样、请求预算与排队 |
| [frontend/src](../frontend/src) | 控制台页面、业务逻辑和中英文文案 |
| [web](../web) | 内嵌控制台及静态资源 |
| [assets/brand](../assets/brand/README.md) | 项目标志和控制台图标，站点图标由 Go 单独嵌入 |

## 前端验证

控制台默认简体中文。登录页可切换英文，登录后在顶栏或 **设置 → 显示偏好** 中选择语言和显示时区。概览、使用统计、日志和导出都跟随所选时区。切换时区不会改变每日额度的重置时刻或定时任务的执行时间。详见[控制台语言和时间](console-localization.md)。

使用 Node.js 24.19.0。运行 `npm.cmd --prefix frontend ci --ignore-scripts --no-audit --no-fund` 按锁文件重建前端依赖。已有完整依赖缓存时可加 `--offline`。浏览器测试还需要与 `playwright-core` 匹配的 Chromium。首次安装可运行 `node frontend/node_modules/playwright-core/cli.js install chromium`，离线运行前请准备好浏览器缓存。

```powershell
npm.cmd --prefix frontend test
npm.cmd --prefix frontend run typecheck
npm.cmd --prefix frontend run test:build
node scripts/build-frontend.mjs --check
npm.cmd --prefix frontend run test:e2e
```

`frontend/src` 是控制台的唯一源码。改动后先运行 `npm.cmd --prefix frontend run build`，再跑上面的检查。构建把 `frontend/src` 编译到 `web/dist`，由 `web/embed.go` 嵌入网关，源码和 `web/dist` 要一起提交。`--check` 只核对两者是否一致，不写文件。使用 Git 时可运行 `git diff --stat -- frontend web/dist assets/brand` 查看变更范围。

浏览器测试使用临时浏览器上下文与本机回环模拟 API，默认测试 `web/dist`。要测试另一份构建，可将 `CONSOLE_DIST` 临时设为它的**绝对目录**，核验后恢复环境变量。

`typecheck` 和 `build` 都先执行 `vue-tsc --noEmit`，覆盖 TypeScript、Vue 组件脚本和模板。模板启用 `strictTemplates`，允许标准的 `data-*`、`aria-*` 和根元素 `title` 属性。开发依赖锁定 TypeScript 6.0.3，当前 Vue 检查工具依赖的 Volar 要求 TypeScript 低于 7。

`node scripts/build-frontend.mjs --export <新目录>` 在源码目录之外生成一份定制的 Go 源码、站点图标和控制台。域名和机器名取自 `GATEWAY_PRESET_HOST`、`GATEWAY_BUILD_ADMIN_HOST` 和 `GATEWAY_BUILD_LABEL`。定制构建会复制源码目录中的 Go 文件（包括尚未提交的文件），并嵌入指定的域名和机器标签。请在独立干净的目录中使用。公开源码应从已核对的 Git 树归档。

使用统计页的 [接口约定与合成响应](usage-api.md) 说明了如何从临时 SQLite 库生成五组 Go 响应并与前端样例核对。浏览器测试里的手工数值用于固定展示效果。

### 修改后台配置页面

- [editor.ts](../frontend/src/editor.ts) 管理一次弹窗编辑、提交和错误提示。[records.ts](../frontend/src/records.ts) 管理跨页面列表、行锁与乱序响应。编辑时保留打开弹窗时的版本，提交完成后通过 `adopt` 更新记录。
- [providerWork.ts](../frontend/src/providerWork.ts) 将同一批 Provider 的操作锁、关联写入和模型重读绑定在一起。两个 Route 删除入口共用 [routes/writes.ts](../frontend/src/features/routes/writes.ts)。从模型目录发起时以模型归属登记计数，以内嵌 Route 的版本确认删除。
- [模型目录](../frontend/src/features/providers/catalog.ts)和[批量清理](../frontend/src/features/providers/cleanup.ts)的状态随 Providers 页面保留。切换弹窗时要保留搜索和输入。设置分区共用页面上的草稿和保存锁，离开账号分区时清除密码。
- [配置写入回归](../frontend/e2e/writes.test.mjs) 按功能分组。只运行这一批可用 `node --test frontend/e2e/writes.test.mjs`。要扩大乱序用例的样本，在单次测试进程中将 `SEEDS` 设为 `60000` 并运行 `node --test frontend/src/editor.test.mjs`。

## 后端验证

使用本机 Linux 或 WSL、Go 1.26.10 或兼容版本及 C 编译器。首次构建前可用 `go mod download` 准备模块缓存。只使用临时测试库和进程内模拟服务。

```bash
export GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off CGO_ENABLED=1
gofmt -l assets/brand cmd internal tools web
go test -buildvcs=false ./...
go vet -buildvcs=false ./...
```

`-buildvcs=false` 关闭构建时的版本控制信息探测，也可在没有 Git 元数据的源码包中使用。运行服务前，显式把 `GATEWAY_DB` 指向独立临时目录下的数据库文件（例如 `$tmp/gateway.db`），确保监听地址为回环。不要直接使用默认数据库路径或其他实例的数据。服务端时间统计、价格和权限应与现有契约保持一致。

### 性能和协议回归

在 **设置 → 网关设置 → 内存上限** 留空即可自动计算，也可填写整数 MiB。保存后立即生效。在 **系统状态** 可查看有效值、来源、当前压力、等待和容量拒绝。旧的五个 `GATEWAY_CHAT_*` 准入变量仅在启动时提示迁移。

[内存设置与实测方法](performance.md) 介绍软上限、容器保护和观测指标。使用[离线复测命令](performance.md#离线复测)检查慢上传、混合并发、低内存和长短请求同时到达时的表现。

[回环压测与查询基准](gateway-benchmarks.md) 包含可复测的命令、采样口径和容量拒绝说明。[适配器契约](adapter-contract.md) 列出新增上游协议所需的能力、错误处理、用量和终态测试。测试使用本地模拟服务。

## 源码包与兼容性检查

- 在仓库中执行 `node scripts/check-secrets.mjs` 检查暂存的文件。可选的 `--history` 另外检查可达历史中的凭据模式。两种检查均不能代替人工审查。
- 确认准备归档的提交后，使用 `git archive --format=zip --prefix=feathergate/ -o ../feathergate-source.zip "HEAD^{tree}"` 从已提交的文件树生成不含 Git 历史和提交注释的源码包。请先确认输出文件名未占用。解压后在安装任何依赖之前，运行 `node scripts/check-secrets.mjs --source`。该模式扫描脚本所在的独立源码包，遇到 Git 元数据、符号链接或依赖目录会失败。
- 执行 `python3 scripts/verify-rollback.py /path/to/previous /path/to/current --previous-username example-admin --check-data` 使用两个可信的本机程序、临时库与回环模拟上游演练升级、重启和回滚。旧程序需支持自定义账号。测试同版本的不同构建时加 `--allow-same-version`。使用 schema 11 的旧版及 SQLite 3.35 以上时，加 `--legacy-usage-order` 检查另一种历史日志列顺序。
- `tools/docs-audit` 仅在手动运行时联网读取上游的公开文档。常规测试无需访问供应商。

## 提交

请按[贡献指南](../CONTRIBUTING.md)说明改动和测试结果。不要提交依赖目录、缓存、测试数据库或临时脚本输出。
