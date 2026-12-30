# 六页终端演示

以下图片由生产 Go 界面的离线 `preview` 生成，数据完全虚构。城市为公开城市中心参考，节点名称、延迟、配置、日志和流量均为演示值，图片没有个人信息或隐藏元数据。

![首页](home.png)
![节点](nodes.png)
![订阅](subscriptions.png)
![流量](traffic.png)
![日志](logs.png)
![设置](settings.png)

复现：先构建程序，再运行 `python3 scripts/generate_public_preview.py --binary ./mihomo-menu-native`。不连接网络或控制接口。
