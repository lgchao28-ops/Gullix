# Windows 到 Android IPv4 出口

当前实现把 Windows 端的 TUN IPv4 流量通过 Gullix 数据流送到 Android。Android 端在用户态维护 TCP、UDP 会话，并使用 Android 应用 UID 的普通网络连接访问蜂窝网络或 Wi‑Fi。Android 只需要用户确认 `VpnService` 权限，不需要 Root。

## 使用方式

1. 在 Android 和 Windows 两端启动 Gullix 核心并连接设备。
2. 在 Android 端开启 TUN 组网并通过系统 VPN 授权。
3. 在 Windows 端开启 TUN 组网。
4. 打开 Android 设备详情，选择“启用 Android 出口”。
5. Windows 会为 `0.0.0.0/1` 和 `128.0.0.0/1` 添加 Wintun 路由，并为 Gullix 当前 QUIC 端点添加物理网卡 `/32` 绕行路由。

Windows 端关闭 TUN 或连接断开时，路由按创建顺序逆序清理。连接详情中的“传输路径”使用现有 relay 公钥状态显示直连或中继。

## 当前边界

- 首版只处理 IPv4 TCP 和 UDP。DNS 使用 UDP，因此常见 IPv4 DNS 查询可以通过 Android 出口。
- IPv6、ICMP、IPv4 分片、复杂 TCP 选项和多路径切换暂未纳入首版。
- Android 出口会话使用用户态 NAT。Android 端系统自身的其他应用不会自动共享该出口。
- Windows 全流量路由要求 Gullix 外层连接存在可用 IPv4 端点。只有 IPv6 外层端点时，出口请求会失败并清理已创建的 TUN。
- Windows 上已有的更具体局域网路由会优先于两条 `/1` 路由，因此首版主要覆盖公网 IPv4 流量。若要让局域网私有地址也经过 Android，需要额外的路由策略。
- 出口数据面的公网地址需要在 Windows 上通过受控公网服务验证，当前代码仓库没有 Android 实机验收环境。
