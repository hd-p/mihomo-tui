# 安装与运行

要求 Linux、Go 1.24+、已安装的 Mihomo 和可用的本地控制接口。仓库不提供个人设备地址、登录信息、订阅或控制密钥。

```sh
go build -trimpath -o mihomo-menu-native ./cmd/mihomo-menu
sudo install -m 755 mihomo-menu-native /usr/local/libexec/mihomo-tui-current/mihomo-menu-native
sudo install -m 755 deploy/mihomo-menu-go /usr/local/bin/mihomo-menu
mihomo-menu
```

安装前建立目标目录；若使用版本目录与符号链接，应先校验候选并保留上一版本。`scripts/install_go_remote.py` 是完整安装辅助工具，可能更新采集器，使用前应检查服务模板。仅更新界面时直接替换独立版本并原子切换入口，不需要重启核心或采集器。

默认读取 `/etc/mihomo/config.yaml`、`/etc/mihomo/controller.secret` 和本地控制接口；状态存于 `/var/lib/mihomo-tui`，配置与密钥按程序要求设置私有权限。采集器模板为 `deploy/mihomo-tui-collector-go.service`，需替换模板版本路径后再安装。

桌面用户从 `MIHOMO_DESKTOP_USER` 或 sudo 提供的调用用户解析，桌面会话与文件所有者必须匹配。订阅文件默认使用该用户的个人目录，也可通过 `MIHOMO_SUBSCRIPTION_FILE` 指定绝对路径；不要把链接或凭据写入仓库。

离线地图数据库可单独安装于 `/var/lib/mihomo-tui/geo/dbip-city-lite.mmdb`，root 所有且不可被其他用户写入。数据库并不包含在仓库中；缺少数据库时保留名称参考，不查询 DNS 或探测出口。数据库来源与许可应随部署独立保留。

这些路径是通用安装位置，示例不包含某台设备的真实目录、账户或网络设置。此次隐私清理没有部署到运行中的机器，也没有改变其网络。
