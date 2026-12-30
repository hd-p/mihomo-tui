# Mihomo TUI

以 Go、Bubble Tea 和 Lip Gloss 实现的中文终端管理界面。通过本地 Mihomo 控制接口管理节点、订阅、流量、日志与网络模式，支持 ARM64 和 amd64。当前代码版本为 2.4.6。

![首页演示](design/public-preview/home.png)

仓库中的所有截图由虚构数据离线生成，不包含真实设备、IP、账号、订阅、访问历史或个人目录。原始截图、实机测试记录和内部参考资料不在公开仓库中。

## 功能

- 首页：单张世界地图、紧凑城市节点、延迟颜色、当前连接、网络开关和实时流量。
- 节点：策略组与节点分层选择、搜索、排序、单个／全量测试。
- 订阅：添加、导入、更新、启用和删除配置，支持本地备份。
- 流量：日／周／月统计、趋势、应用／域名／节点排行和采集覆盖率。
- 日志：筛选、搜索、暂停跟随、导出和诊断。
- 设置：外观、代理端口、统计设置、备份／恢复与高级选项。

方向键移动或切换区域，Enter 确认／开关，Esc 返回，`?` 查看帮助，`q` 退出。最小交互窗口为 36×12；完整地图推荐宽窗口。

## 构建

需要 Go 1.24 或更新版本。

```sh
go build -trimpath -o mihomo-menu-native ./cmd/mihomo-menu
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -o mihomo-menu-arm64 ./cmd/mihomo-menu
go test -race ./...
go vet ./...
```

运行需要已安装的 Mihomo、本地控制接口和管理员权限。部署说明见[安装](docs/INSTALLATION.md)，功能与操作见[使用](docs/USAGE.md)。旧 Python 兼容实现仍保留，默认 Go 入口不依赖 Python。

## 演示与隐私

[六页演示](design/public-preview/README.md)使用可复现的虚构数据，说明终端表现。位置是城市参考／离线 IP 数据库估计，连接线为示意，不代表实际网络路径。

```sh
python3 -m pip install -r requirements-preview.txt
python3 scripts/generate_public_preview.py --binary ./mihomo-menu-native
python3 scripts/check_repository_privacy.py
```

截图生成器只调用离线 `preview`，不连接控制接口。原始截图、终端录制、实机状态、私有数据库和订阅文件由忽略规则与发布检查拦截。见[隐私说明](docs/PRIVACY.md)。

## 目录

- `cmd/`、`internal/`：Go 界面、后端、配置事务与统计。
- `deploy/`：启动器和采集器服务模板。
- `scripts/`：安装、演示生成、校验与隐私检查。
- `docs/`：公开使用说明。
- `design/public-preview/`：虚构数据与六页图片。
- `mihomo_*.py`：历史兼容实现与测试。

系统代理适用于采用 GNOME 设置的应用；终端、容器和服务可能需要各自配置。统计从采集器运行后建立，短连接与分类归因存在覆盖限制。
