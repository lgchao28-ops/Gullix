part of 'app.dart';

extension _Dialogs on _GullixShellState {
  String get tunPlatformRequirement {
    if (macOS) {
      return c.tr(
        'macOS 使用系统自带的虚拟网卡。开启 TUN 时，请在 macOS 系统弹窗中完成管理员授权，无需安装 Wintun。',
        'macOS uses its built-in virtual adapter. Approve the macOS administrator prompt when enabling TUN; no Wintun driver is needed.',
      );
    }
    if (windows) {
      return c.tr(
        'Windows 需要以管理员身份运行 Gullix，并使用安装包内对应架构的 Wintun。',
        'On Windows, run Gullix as administrator and use the bundled Wintun driver.',
      );
    }
    return c.tr(
      '核心需要虚拟网卡和路由配置权限。',
      'The core needs permission to create virtual adapters and configure routes.',
    );
  }

  Future<void> lighthouseSettings() async {
    var useCustom = c.gateway.usesCustomLighthouse;
    var name = c.gateway.customLighthouse?.name ?? '';
    var address = c.gateway.customLighthouse?.address ?? '';
    var key = c.gateway.customLighthouse?.publicKey ?? '';
    String? error;
    final selection = await showDialog<({bool useCustom, LighthouseStatus? entry})>(
      context: context,
      builder: (ctx) => StatefulBuilder(
        builder: (ctx, update) => AlertDialog(
          title: Text(c.tr('自动寻址', 'Device discovery')),
          content: SizedBox(
            width: 520,
            child: SingleChildScrollView(
              child: Column(
                mainAxisSize: MainAxisSize.min,
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  SegmentedButton<bool>(
                    segments: [
                      ButtonSegment(
                        value: false,
                        icon: const Icon(Icons.auto_awesome_outlined),
                        label: Text(c.tr('自动灯塔', 'Automatic')),
                      ),
                      ButtonSegment(
                        value: true,
                        icon: const Icon(Icons.cell_tower_outlined),
                        label: Text(c.tr('自定义灯塔', 'Custom lighthouse')),
                      ),
                    ],
                    selected: {useCustom},
                    onSelectionChanged: (mode) => update(() {
                      useCustom = mode.single;
                      error = null;
                    }),
                  ),
                  const SizedBox(height: 16),
                  Text(
                    useCustom
                        ? c.tr(
                            'Gullix 将连接你指定的灯塔，并验证它的公钥。请输入部署时显示的地址和灯塔公钥。',
                            'Gullix connects to your chosen lighthouse and verifies its public key. Use the address and key printed by the installer.',
                          )
                        : c.tr(
                            'Gullix 会从公共灯塔池选择稳定的灯塔，并在连接失效时自动切换。',
                            'Gullix selects a stable lighthouse from the public pool and switches when the connection fails.',
                          ),
                  ),
                  if (useCustom) ...[
                    const SizedBox(height: 16),
                    TextFormField(
                      key: const ValueKey('lighthouse-name'),
                      initialValue: name,
                      maxLength: 64,
                      decoration: InputDecoration(
                        labelText: c.tr('灯塔名称', 'Name'),
                      ),
                      onChanged: (value) => name = value,
                    ),
                    TextFormField(
                      key: const ValueKey('lighthouse-address'),
                      initialValue: address,
                      decoration: InputDecoration(
                        labelText: c.tr('UDP 地址', 'UDP address'),
                        hintText: 'lighthouse.example.com:5504',
                      ),
                      onChanged: (value) => address = value,
                    ),
                    const SizedBox(height: 10),
                    TextFormField(
                      key: const ValueKey('lighthouse-key'),
                      initialValue: key,
                      maxLength: 64,
                      autocorrect: false,
                      enableSuggestions: false,
                      decoration: InputDecoration(
                        labelText: c.tr('灯塔公钥', 'Public key'),
                      ),
                      onChanged: (value) => key = value,
                    ),
                  ],
                  if (error case final message?)
                    Text(
                      message,
                      style: TextStyle(color: Theme.of(ctx).colorScheme.error),
                    ),
                  if (useCustom == c.gateway.usesCustomLighthouse)
                    ...c.snapshot.lighthouses.map(
                      (entry) => Padding(
                        padding: const EdgeInsets.only(top: 10),
                        child: Text(
                          '${!useCustom && entry.selected ? c.tr('自动选用 · ', 'Selected · ') : ''}${entry.name} · ${switch (entry.state) {
                            'available' => c.tr('发现服务可用', 'Discovery available'),
                            'connecting' => c.tr('正在连接', 'Connecting'),
                            'unresponsive' => c.tr('发现服务未响应', 'Discovery unavailable'),
                            _ => c.tr('连接失败，将自动重试', 'Connection failed, retrying'),
                          }}${entry.available ? ' · ${entry.latencyMs} ms' : ''}'
                          '${entry.successRate == null ? '' : ' · ${c.tr('成功率', 'Success rate')} ${(entry.successRate! * 100).round()}%'}',
                        ),
                      ),
                    ),
                ],
              ),
            ),
          ),
          actions: [
            TextButton(
              onPressed: () => Navigator.pop(ctx),
              child: Text(c.tr('取消', 'Cancel')),
            ),
            FilledButton(
              onPressed: () {
                LighthouseStatus? entry;
                if (useCustom) {
                  entry = LighthouseStatus(
                    name: name.trim().isEmpty
                        ? c.tr('自定义灯塔', 'Custom lighthouse')
                        : name.trim(),
                    address: address.trim(),
                    publicKey: key.trim().toLowerCase(),
                  );
                  if (!entry.validEndpoint ||
                      entry.publicKey == c.snapshot.publicKey ||
                      c.snapshot.trustedDevices.containsKey(entry.publicKey)) {
                    update(
                      () => error = c.tr(
                        '请输入有效的主机名或 IP、UDP 端口和 64 位灯塔公钥。公钥须与本机及已信任的普通设备不同。',
                        'Enter a valid host, UDP port, and 64-character lighthouse public key. Use a key distinct from yours and trusted devices.',
                      ),
                    );
                    return;
                  }
                }
                Navigator.pop(ctx, (useCustom: useCustom, entry: entry));
              },
              child: Text(c.tr('保存', 'Save')),
            ),
          ],
        ),
      ),
    );
    if (!mounted || selection == null) return;
    final failure = await c.run(
      () => c.gateway.configureLighthouse(
        useCustom: selection.useCustom,
        custom: selection.entry,
      ),
    );
    if (mounted && failure != null) toast(failure, error: true);
  }

  Future<void> copy(String value, String name) async {
    await Clipboard.setData(ClipboardData(text: value));
    toast(c.tr('已复制$name', 'Copied $name'));
  }

  Future<void> showActivity() async {
    await showDialog<void>(
      context: context,
      builder: (ctx) => AlertDialog(
        title: Text(c.tr('活动与诊断', 'Activity and diagnostics')),
        content: SizedBox(
          width: 650,
          height: 380,
          child: ListenableBuilder(
            listenable: c,
            builder: (context, child) => Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text(
                  c.gateway.demo
                      ? c.tr('当前为演示模式', 'Demo mode')
                      : '本地核心 · ${c.connected ? '已连接' : '未连接'}',
                  style: const TextStyle(fontSize: 12),
                ),
                const SizedBox(height: 8),
                if (c.error != null)
                  Text(
                    c.error!,
                    style: const TextStyle(
                      fontSize: 11,
                      color: Color(0xFFCA795F),
                    ),
                  ),
                const Divider(),
                Expanded(
                  child: ListView(
                    children: [for (final a in c.activities) activityRow(a)],
                  ),
                ),
              ],
            ),
          ),
        ),
        actions: [
          TextButton(
            onPressed: () => copy(
              c.activities
                  .map(
                    (a) =>
                        '${a.time.toIso8601String()} ${a.error ? 'ERROR' : 'INFO'} ${a.message}',
                  )
                  .join('\n'),
              c.tr('诊断记录', 'Diagnostics log'),
            ),
            child: Text(c.tr('复制记录', 'Copy logs')),
          ),
          TextButton(
            onPressed: () => Navigator.pop(ctx),
            child: Text(c.tr('关闭', 'Close')),
          ),
        ],
      ),
    );
  }

  Future<void> confirmAction(
    String title,
    String body,
    Future<void> Function() action,
    String success,
  ) async {
    final yes = await showDialog<bool>(
      context: context,
      builder: (ctx) => AlertDialog(
        title: Text(title),
        content: SizedBox(width: 420, child: Text(body)),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(ctx, false),
            child: Text(c.tr('取消', 'Cancel')),
          ),
          FilledButton(
            onPressed: () => Navigator.pop(ctx, true),
            child: Text(c.tr('确认', 'Confirm')),
          ),
        ],
      ),
    );
    if (yes == true) await perform(action, success: success);
  }

  Future<void> confirmStop() => confirmAction(
    c.tr('停止本地核心？', 'Stop the local core?'),
    c.tr(
      '设备连接和转发服务将中断。之后可以随时重新启动。',
      'Device connections and forwarded services will disconnect. You can restart at any time.',
    ),
    c.gateway.stop,
    c.tr('本地核心已停止', 'Local core stopped'),
  );
  Future<void> onboarding() async {
    final defaultName = mobile
        ? c.tr('我的 Android 设备', 'My Android device')
        : '我的Windows电脑';
    final value = await inputDialog(
      c.tr(mobile ? '为这台设备命名' : '为这台电脑命名', 'Name this device'),
      c.tr('设备名称', 'Device name'),
      defaultName,
      helper: c.tr(
        '激活后自动追加官网用户名标签，例如“$defaultName#panda”。同账号同名设备还会追加短设备标识。私钥只保存在本地。',
        'Activation adds your account tag, like #panda. Devices with duplicate names get a short device identifier. The private key stays on this device.',
      ),
      validate: validName,
    );
    if (value != null) {
      await perform(
        () async {
          await c.gateway.createIdentity(value);
        },
        success: c.tr(
          '本机身份已创建，请导入激活 Key',
          'Identity created. Import an activation key.',
        ),
      );
      if (c.gateway.initialized && mounted) await activateDevice();
    }
  }

  Future<void> activateDevice() async {
    final key = await inputDialog(
      mobile
          ? c.tr('激活这台 Android 设备', 'Activate this Android device')
          : c.tr('激活这台 Windows 电脑', 'Activate this Windows device'),
      c.tr('官网激活 Key', 'Portal activation key'),
      '',
      helper: c.tr(
        '访问 2t2t.top 注册并验证邮箱，在控制台复制 GX1- 开头的激活 Key。认证会绑定本机公钥，私钥保留在本地。',
        'Register and verify your email at 2t2t.top, then copy the GX1 key from the dashboard. Activation registers the device public key. The private key stays local.',
      ),
      obscure: true,
      validate: (value) => RegExp(r'^GX1-[0-9a-f]{64}$').hasMatch(value.trim())
          ? null
          : c.tr('请输入完整的 GX1- 激活 Key', 'Enter the full GX1 activation key'),
    );
    if (key == null) return;
    await perform(() async {
      await c.gateway.activate(key.trim());
      await c.gateway.start();
    }, success: c.tr('设备已激活，核心已启动', 'Device activated and core started'));
  }

  String? validName(String s) =>
      s.trim() != s ||
          s.isEmpty ||
          s == 'null' ||
          s.runes.length > 64 ||
          RegExp(r'[|\r\n\x00=\[\];]').hasMatch(s)
      ? c.tr(
          '名称不能为空或包含协议、配置分隔符',
          'Enter a name without protocol or configuration delimiters',
        )
      : null;
  String? validPort(String s) {
    final p = int.tryParse(s);
    return p == null || p < 1 || p > 65535
        ? c.tr('端口范围为 1–65535', 'Port must be between 1 and 65535')
        : null;
  }

  String? validAddress(String s) {
    final split = s.lastIndexOf(':');
    if (split < 1) {
      return c.tr('请输入 主机名或IP:端口', 'Enter a hostname or IP with a port');
    }
    return validPort(s.substring(split + 1));
  }

  String? validMappingAddress(String? value) {
    final address = value?.trim() ?? '';
    final parts = RegExp(r'^(\[[^\]]+\]|[^:]+):([0-9]+)$').firstMatch(address);
    if (parts != null) {
      final host = parts[1]!;
      final bracketed = host.startsWith('[') && host.endsWith(']');
      final literal = bracketed ? host.substring(1, host.length - 1) : host;
      final ip = InternetAddress.tryParse(literal);
      if (host.toLowerCase() == 'localhost' ||
          (ip != null &&
              !literal.contains('%') &&
              bracketed == (ip.type == InternetAddressType.IPv6))) {
        return validPort(parts[2]!);
      }
    }
    return c.tr(
      '请输入本机 IP:端口，IPv6 请用方括号括起',
      'Enter a local IP and port. Enclose IPv6 addresses in brackets.',
    );
  }

  Future<String?> inputDialog(
    String title,
    String label,
    String initial, {
    String? helper,
    bool obscure = false,
    String? Function(String)? validate,
  }) async {
    final controller = TextEditingController(text: initial),
        form = GlobalKey<FormState>();
    final result = await showDialog<String>(
      context: context,
      builder: (ctx) => AlertDialog(
        title: Text(title),
        content: SizedBox(
          width: 440,
          child: Form(
            key: form,
            child: Column(
              mainAxisSize: MainAxisSize.min,
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                if (helper != null) ...[
                  Text(
                    helper,
                    style: const TextStyle(fontSize: 12, height: 1.7),
                  ),
                  const SizedBox(height: 18),
                ],
                TextFormField(
                  controller: controller,
                  obscureText: obscure,
                  enableSuggestions: !obscure,
                  autocorrect: !obscure,
                  autofocus: true,
                  decoration: InputDecoration(labelText: label),
                  validator: (v) => validate?.call(v ?? ''),
                  onFieldSubmitted: (_) {
                    if (form.currentState!.validate()) {
                      Navigator.pop(ctx, controller.text);
                    }
                  },
                ),
              ],
            ),
          ),
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(ctx),
            child: Text(c.tr('取消', 'Cancel')),
          ),
          FilledButton(
            onPressed: () {
              if (form.currentState!.validate()) {
                Navigator.pop(ctx, controller.text);
              }
            },
            child: Text(c.tr('确定', 'OK')),
          ),
        ],
      ),
    );
    Future<void>.delayed(const Duration(milliseconds: 400), controller.dispose);
    return result;
  }

  Future<void> renameDevice() async {
    final current = c.snapshot.name;
    final tagStart = current.indexOf('#');
    final tag = tagStart < 0 ? '' : current.substring(tagStart);
    final value = await inputDialog(
      c.tr('修改设备名称', 'Rename device'),
      c.tr('设备名称（前缀）', 'Device name (prefix)'),
      tagStart < 0 ? current : current.substring(0, tagStart),
      helper: tag.isEmpty
          ? c.tr('保存后重启核心生效。', 'Restart the core to apply the saved name.')
          : '账号标签 $tag 固定。保存后重启核心生效。',
      validate: (name) => name.contains('#')
          ? c.tr(
              '账号标签固定，请只输入设备名称',
              'The account tag is fixed. Enter only the device name.',
            )
          : validName('$name$tag'),
    );
    if (value != null) {
      await perform(
        () => c.gateway.saveName(value),
        success: c.tr(
          '名称已保存，重启核心后生效',
          'Name saved. Restart the core to apply it.',
        ),
      );
    }
  }

  Future<void> addDevice() async {
    final addr = TextEditingController(),
        key = TextEditingController(),
        label = TextEditingController();
    final form = GlobalKey<FormState>();
    var byAddress = false;
    final result = await showDialog<int>(
      context: context,
      builder: (ctx) => StatefulBuilder(
        builder: (ctx, setLocal) => AlertDialog(
          title: Text(c.tr('连接另一台设备', 'Connect a device')),
          content: SizedBox(
            width: 480,
            child: SingleChildScrollView(
              child: Form(
                key: form,
                child: Column(
                  mainAxisSize: MainAxisSize.min,
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text(
                      c.tr(
                        '输入对方的设备公钥即可发起连接。对方首次收到你的请求时，可以直接接受或拒绝。',
                        'Enter the other device’s public key to connect. On the first request, the other device can accept or decline.',
                      ),
                      style: TextStyle(fontSize: 12, height: 1.7),
                    ),
                    const SizedBox(height: 18),
                    SegmentedButton<bool>(
                      segments: [
                        ButtonSegment(
                          value: false,
                          label: Text(c.tr('通过公钥发现', 'Discover by public key')),
                        ),
                        ButtonSegment(
                          value: true,
                          label: Text(c.tr('通过地址', 'By address')),
                        ),
                      ],
                      selected: {byAddress},
                      onSelectionChanged: (s) =>
                          setLocal(() => byAddress = s.first),
                    ),
                    const SizedBox(height: 19),
                    if (byAddress) ...[
                      TextFormField(
                        controller: addr,
                        decoration: InputDecoration(
                          labelText: c.tr('对方地址', 'Peer address'),
                          hintText: '192.168.1.10:5502',
                        ),
                        validator: (s) => validAddress(s ?? ''),
                      ),
                      const SizedBox(height: 15),
                    ],
                    TextFormField(
                      controller: key,
                      maxLines: 2,
                      decoration: InputDecoration(
                        labelText: byAddress
                            ? c.tr(
                                '对方公钥（加入本机信任）',
                                'Peer public key (add to trust)',
                              )
                            : c.tr('对方公钥', 'Peer public key'),
                        hintText: c.tr(
                          '64 位十六进制公钥',
                          '64-character hexadecimal public key',
                        ),
                      ),
                      validator: (s) =>
                          RegExp(r'^[a-fA-F0-9]{64}$').hasMatch(s ?? '')
                          ? null
                          : c.tr(
                              '请输入有效的 64 位设备公钥',
                              'Enter a valid 64-character device public key',
                            ),
                    ),
                    const SizedBox(height: 15),
                    TextFormField(
                      controller: label,
                      decoration: InputDecoration(
                        labelText: c.tr('信任备注（可选）', 'Trust label (optional)'),
                        hintText: c.tr('例如：家里的 NAS', 'Example: Home NAS'),
                      ),
                      validator: (s) => RegExp(r'[\r\n\x00=]').hasMatch(s ?? '')
                          ? c.tr(
                              '备注包含无效字符',
                              'Label contains invalid characters',
                            )
                          : null,
                    ),
                    const SizedBox(height: 16),
                    infoBox(
                      byAddress
                          ? c.tr(
                              '先尝试输入的 IP 或域名与 UDP 端口。直连失败后，使用已信任的设备公钥通过灯塔发现，必要时尝试可用的受信设备中继。',
                              'Enter the device IP or hostname with its UDP port. Gullix tries that address first, then uses the trusted public key for discovery and relay fallback.',
                            )
                          : c.tr(
                              '通过灯塔查找对方并尝试直连或打洞，网络不通时尝试可用的中继。',
                              'Enter the other device’s public key. Gullix discovers the device across the lighthouse network, tries a direct connection, and falls back to an available trusted relay.',
                            ),
                      Icons.info_outline,
                    ),
                  ],
                ),
              ),
            ),
          ),
          actions: [
            TextButton(
              onPressed: () => Navigator.pop(ctx),
              child: Text(c.tr('取消', 'Cancel')),
            ),
            TextButton(
              onPressed: () {
                if (RegExp(r'^[a-fA-F0-9]{64}$').hasMatch(key.text.trim()) &&
                    !RegExp(r'[\r\n\x00=]').hasMatch(label.text)) {
                  Navigator.pop(ctx, 0);
                } else {
                  form.currentState!.validate();
                }
              },
              child: Text(c.tr('仅授权，等待对方', 'Trust only')),
            ),
            FilledButton(
              onPressed: () {
                if (form.currentState!.validate()) Navigator.pop(ctx, 1);
              },
              child: Text(
                byAddress
                    ? c.tr('授权并连接', 'Trust and connect')
                    : c.tr('发起连接', 'Connect'),
              ),
            ),
          ],
        ),
      ),
    );
    if (result != null) {
      final address = addr.text.trim(),
          publicKey = key.text.trim().toLowerCase(),
          note = label.text;
      if (result == 1 && mounted) {
        toast(
          c.tr(
            '正在连接，首次连接可能需要对方确认',
            'Connecting. The peer may need to accept your request.',
          ),
        );
      }
      await perform(
        () async {
          if (result == 0 || byAddress) {
            await c.gateway.trust(publicKey, note);
          }
          if (result == 0) return;
          if (byAddress) {
            await c.gateway.connectAddress(address, expectedKey: publicKey);
          } else {
            await c.gateway.connectKey(publicKey);
          }
        },
        success: result == 0
            ? c.tr(
                '已授权对方。对方现在可以发起连接。',
                'Trust saved. The other device can now initiate a connection.',
              )
            : byAddress
            ? c.tr(
                '连接请求已完成，请查看设备状态',
                'Connection request completed. Check device status.',
              )
            : c.tr('已通过公钥建立连接', 'Connected by public key'),
      );
    }
    Future<void>.delayed(const Duration(milliseconds: 400), () {
      addr.dispose();
      key.dispose();
      label.dispose();
    });
  }

  Future<void> deviceDetails(Device d) async {
    final traffic = !d.online || !c.connected || d.key.isEmpty
        ? null
        : c.gateway.peerTraffic(d.key);
    await showDialog<void>(
      context: context,
      builder: (ctx) => AlertDialog(
        title: Row(
          children: [
            Icon(deviceIcon(d.name), color: blue),
            const SizedBox(width: 12),
            Flexible(child: Text(d.name)),
          ],
        ),
        content: SizedBox(
          width: 530,
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              statusPill(
                deviceStatus(d),
                d.online ? green : const Color(0xFF98A2B4),
              ),
              if (d.accountPeer) ...[
                const SizedBox(height: 8),
                accountPeerBadge(),
              ],
              const SizedBox(height: 20),
              if (d.address.isNotEmpty)
                detailLine(c.tr('设备地址', 'Device address'), d.address),
              detailLine(
                c.tr('传输路径', 'Transport path'),
                d.relayKey.isEmpty
                    ? c.tr('直连 / UDP 打洞', 'Direct / UDP hole punch')
                    : c.tr(
                        '经中继：${shortKey(d.relayKey)}',
                        'Relayed via ${shortKey(d.relayKey)}',
                      ),
              ),
              if (traffic != null)
                FutureBuilder<PeerTraffic?>(
                  future: traffic,
                  builder: (context, snapshot) {
                    final data = snapshot.data;
                    if (data == null) return const SizedBox.shrink();
                    return detailLine(
                      c.tr('本次连接流量', 'Session traffic'),
                      c.tr(
                        '发送 ${formatPeerBytes(data.sent)} · 接收 ${formatPeerBytes(data.received)} · 丢包 ${(data.lossRate * 100).toStringAsFixed(1)}%',
                        'Sent ${formatPeerBytes(data.sent)} · Received ${formatPeerBytes(data.received)} · ${(data.lossRate * 100).toStringAsFixed(1)}% loss',
                      ),
                    );
                  },
                ),
              detailLine(
                c.tr('连接时间', 'Connected at'),
                d.since.isEmpty ? c.tr('暂无', 'None') : d.since,
              ),
              detailLine(c.tr('设备公钥', 'Device public key'), shortKey(d.key)),
              TextButton.icon(
                onPressed: () => copy(d.key, c.tr('设备公钥', 'Device public key')),
                icon: const Icon(Icons.copy, size: 14),
                label: Text(c.tr('复制完整公钥', 'Copy full public key')),
              ),
              const Divider(),
              const SizedBox(height: 12),
              Text(
                c.tr('虚拟组网', 'Virtual network'),
                style: TextStyle(color: ink, fontWeight: FontWeight.w700),
              ),
              const SizedBox(height: 10),
              Text(
                !c.snapshot.tunEnabled
                    ? c.tr(
                        '请先在设置中开启 TUN 模式组网；双方都需开启',
                        'Enable TUN networking in Settings on both devices',
                      )
                    : d.tun.isEmpty
                    ? c.tr(
                        '已允许组网，等待双方就绪；当前尚未分配虚拟地址',
                        'TUN is enabled. Waiting for both devices before assigning an address.',
                      )
                    : c.tr('对端虚拟地址：${d.tun}', 'Peer virtual address: ${d.tun}'),
                style: const TextStyle(fontSize: 12),
              ),
              const SizedBox(height: 9),
              Text(
                mobile
                    ? c.tr(
                        '授权 Android VPN 后，可在其他应用中用对端虚拟 IP 访问服务。',
                        'Allow the Android VPN connection, then use the peer’s virtual IP in other apps.',
                      )
                    : tunPlatformRequirement,
                style: const TextStyle(fontSize: 11, height: 1.8),
              ),
              const SizedBox(height: 15),
              OutlinedButton.icon(
                onPressed: d.online && d.tun.isEmpty && c.snapshot.tunEnabled
                    ? () {
                        Navigator.pop(ctx);
                        confirmAction(
                          c.tr('开启虚拟组网？', 'Enable virtual networking?'),
                          c.tr(
                            mobile
                                ? 'Gullix 将与对端协商虚拟地址，并通过 Android VPN 转发两台设备之间的流量。'
                                : '此操作将请求创建虚拟网卡并修改本机网络配置。请先在两端设置中开启 TUN。',
                            mobile
                                ? 'Gullix will negotiate virtual addresses and carry traffic between the devices over Android VPN.'
                                : 'This creates a virtual adapter and updates local networking. Enable TUN on both devices first.',
                          ),
                          () => c.gateway.deviceAction(
                            d.key.isEmpty ? d.name : d.key,
                            'tun',
                          ),
                          c.tr(
                            '虚拟组网请求已完成',
                            'Virtual network request completed',
                          ),
                        );
                      }
                    : null,
                icon: const Icon(Icons.lan_outlined, size: 17),
                label: Text(
                  d.tun.isEmpty
                      ? c.tr('开启虚拟组网', 'Enable virtual networking')
                      : c.tr('虚拟组网已开启', 'Virtual networking enabled'),
                ),
              ),
              if (!mobile)
                OutlinedButton.icon(
                  onPressed: d.online && d.tun.isEmpty && c.snapshot.tunEnabled
                      ? () {
                          Navigator.pop(ctx);
                          confirmAction(
                            c.tr(
                              '通过此设备访问互联网？',
                              'Use this device as the Internet exit?',
                            ),
                            c.tr(
                              'Windows 的 IPv4 流量将经对端 Android 设备出网。对端必须是支持 Gullix VPN 的 Android 设备。',
                              'Windows IPv4 traffic will leave through the remote Android device. The peer must be an Android device running Gullix VPN.',
                            ),
                            () => c.gateway.deviceAction(
                              d.key.isEmpty ? d.name : d.key,
                              'exit',
                            ),
                            c.tr(
                              'Android 出口请求已发送',
                              'Android exit request sent',
                            ),
                          );
                        }
                      : null,
                  icon: const Icon(Icons.public, size: 17),
                  label: Text(c.tr('启用 Android 出口', 'Use Android exit')),
                ),
            ],
          ),
        ),
        actions: [
          if (d.accountPeer && !d.online)
            TextButton(
              onPressed: c.connected && !c.busy
                  ? () {
                      Navigator.pop(ctx);
                      perform(
                        () => c.gateway.connectKey(d.key),
                        success: c.tr('已连接设备', 'Device connected'),
                      );
                    }
                  : null,
              child: Text(c.tr('连接', 'Connect')),
            ),
          TextButton.icon(
            onPressed: !c.connected || d.key.isEmpty
                ? null
                : () {
                    Navigator.pop(ctx);
                    confirmAction(
                      c.tr('拉黑此设备？', 'Block this device?'),
                      c.tr(
                        '将断开当前连接并屏蔽此公钥。你可以在设置中解除拉黑。',
                        'This disconnects the device and blocks its public key. You can unblock it in Settings.',
                      ),
                      () => c.gateway.setPeerBlock(d.key, d.name),
                      c.tr('设备已拉黑', 'Device blocked'),
                    );
                  },
            icon: const Icon(Icons.block, size: 17),
            label: Text(c.tr('拉黑', 'Block')),
          ),
          TextButton(
            onPressed: () => Navigator.pop(ctx),
            child: Text(c.tr('关闭', 'Close')),
          ),
          FilledButton(
            onPressed: d.online
                ? () {
                    Navigator.pop(ctx);
                    accessService(initialDevice: d);
                  }
                : null,
            child: Text(c.tr('访问服务', 'Access service')),
          ),
        ],
      ),
    );
  }

  Widget detailLine(String label, String value) => Padding(
    padding: const EdgeInsets.symmetric(vertical: 8),
    child: Row(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        SizedBox(
          width: 85,
          child: Text(label, style: const TextStyle(fontSize: 12)),
        ),
        Expanded(
          child: SelectableText(
            value,
            style: TextStyle(fontSize: 12, color: ink),
          ),
        ),
      ],
    ),
  );

  Future<void> publishService() async {
    final ip = TextEditingController(text: '127.0.0.1'),
        port = TextEditingController(),
        note = TextEditingController();
    var protocol = 'tcp';
    final form = GlobalKey<FormState>();
    final yes = await showDialog<bool>(
      context: context,
      builder: (ctx) => StatefulBuilder(
        builder: (ctx, setLocal) => AlertDialog(
          title: Text(c.tr('发布本地服务', 'Publish local service')),
          scrollable: true,
          content: SizedBox(
            width: 460,
            child: Form(
              key: form,
              child: Column(
                mainAxisSize: MainAxisSize.min,
                children: [
                  infoBox(
                    c.tr(
                      '只向已连接、通过授权的设备提供服务。发布前请确保本地应用正在运行。',
                      'Only connected and trusted devices can access this service. Start the local app before publishing.',
                    ),
                    Icons.verified_user_outlined,
                  ),
                  const SizedBox(height: 18),
                  TextFormField(
                    controller: note,
                    decoration: InputDecoration(
                      labelText: c.tr('服务备注', 'Service label'),
                      hintText: c.tr('例如：我的开发网站', 'Example: Development site'),
                    ),
                  ),
                  const SizedBox(height: 15),
                  Row(
                    children: [
                      Expanded(
                        flex: 2,
                        child: TextFormField(
                          controller: ip,
                          decoration: InputDecoration(
                            labelText: c.tr('服务 IP', 'Service IP'),
                          ),
                          validator: (s) =>
                              s == null ||
                                  !RegExp(
                                    r'^(\d{1,3}\.){3}\d{1,3}$',
                                  ).hasMatch(s) ||
                                  s.split('.').any((p) => int.parse(p) > 255)
                              ? c.tr('请输入 IPv4 地址', 'Enter an IPv4 address')
                              : null,
                        ),
                      ),
                      const SizedBox(width: 12),
                      Expanded(
                        child: TextFormField(
                          controller: port,
                          decoration: InputDecoration(
                            labelText: c.tr('端口', 'Port'),
                            hintText: '3000',
                          ),
                          keyboardType: TextInputType.number,
                          validator: (s) => validPort(s ?? ''),
                        ),
                      ),
                    ],
                  ),
                  const SizedBox(height: 17),
                  SegmentedButton<String>(
                    segments: const [
                      ButtonSegment(value: 'tcp', label: Text('TCP')),
                      ButtonSegment(value: 'udp', label: Text('UDP')),
                    ],
                    selected: {protocol},
                    onSelectionChanged: (s) =>
                        setLocal(() => protocol = s.first),
                  ),
                ],
              ),
            ),
          ),
          actions: [
            TextButton(
              onPressed: () => Navigator.pop(ctx, false),
              child: Text(c.tr('取消', 'Cancel')),
            ),
            FilledButton(
              onPressed: () {
                if (form.currentState!.validate()) Navigator.pop(ctx, true);
              },
              child: Text(c.tr('发布服务', 'Publish service')),
            ),
          ],
        ),
      ),
    );
    if (yes == true) {
      await perform(
        () => c.gateway.publish(ip.text, protocol, port.text, note.text),
        success: c.tr('本地服务已发布', 'Local service published'),
      );
    }
    Future<void>.delayed(const Duration(milliseconds: 400), () {
      ip.dispose();
      port.dispose();
      note.dispose();
    });
  }

  Future<void> accessService({Device? initialDevice}) async {
    final devices = c.snapshot.devices.where((d) => d.online).toList();
    if (devices.isEmpty) {
      toast(
        c.tr(
          '先连接一台设备，再访问它发布的服务',
          'Connect a device to access its published services',
        ),
      );
      return;
    }
    var selected = initialDevice ?? devices.first;
    List<PublishedService> services = [];
    PublishedService? chosen;
    bool fetching = true;
    String? remoteError;
    final addr = TextEditingController(text: '127.0.0.1:15000');
    final form = GlobalKey<FormState>();
    Future<void> load(StateSetter setLocal, BuildContext ctx) async {
      final target = selected.key.isEmpty ? selected.name : selected.key;
      setLocal(() {
        fetching = true;
        remoteError = null;
        chosen = null;
      });
      try {
        final list = await c.gateway.remoteServices(target);
        if (ctx.mounted &&
            target == (selected.key.isEmpty ? selected.name : selected.key)) {
          setLocal(() {
            services = list;
            chosen = list.firstOrNull;
          });
        }
      } catch (e) {
        if (ctx.mounted &&
            target == (selected.key.isEmpty ? selected.name : selected.key)) {
          setLocal(() => remoteError = AppController.readableError(e));
        }
      } finally {
        if (ctx.mounted &&
            target == (selected.key.isEmpty ? selected.name : selected.key)) {
          setLocal(() => fetching = false);
        }
      }
    }

    bool requested = false;
    final yes = await showDialog<bool>(
      context: context,
      builder: (ctx) => StatefulBuilder(
        builder: (ctx, setLocal) {
          if (!requested) {
            requested = true;
            WidgetsBinding.instance.addPostFrameCallback(
              (_) => load(setLocal, ctx),
            );
          }
          return AlertDialog(
            title: Text(c.tr('访问远端服务', 'Access remote service')),
            scrollable: true,
            content: SizedBox(
              width: 490,
              child: Form(
                key: form,
                child: Column(
                  mainAxisSize: MainAxisSize.min,
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    DropdownButtonFormField<String>(
                      isExpanded: true,
                      initialValue: selected.key,
                      decoration: InputDecoration(
                        labelText: c.tr('选择设备', 'Choose device'),
                      ),
                      items: [
                        for (final d in devices)
                          DropdownMenuItem(value: d.key, child: Text(d.name)),
                      ],
                      onChanged: (v) {
                        selected = devices.firstWhere((d) => d.key == v);
                        load(setLocal, ctx);
                      },
                    ),
                    const SizedBox(height: 18),
                    if (fetching)
                      const Padding(
                        padding: EdgeInsets.all(20),
                        child: Center(child: CircularProgressIndicator()),
                      ),
                    if (remoteError != null)
                      Text(
                        remoteError!,
                        style: const TextStyle(color: Colors.red),
                      ),
                    if (!fetching && remoteError == null && services.isEmpty)
                      Padding(
                        padding: EdgeInsets.all(14),
                        child: Text(
                          c.tr(
                            '这台设备还没有发布服务',
                            'This device has no published services',
                          ),
                        ),
                      ),
                    if (!fetching && services.isNotEmpty) ...[
                      DropdownButtonFormField<String>(
                        key: ValueKey(
                          '${selected.key}:${services.map((s) => s.name).join(',')}',
                        ),
                        initialValue: chosen?.name,
                        isExpanded: true,
                        decoration: InputDecoration(
                          labelText: c.tr('选择服务', 'Choose service'),
                        ),
                        items: [
                          for (final s in services)
                            DropdownMenuItem(
                              value: s.name,
                              child: Text(
                                '${s.note.isEmpty ? s.address : s.note} · ${s.protocol.toUpperCase()}',
                                overflow: TextOverflow.ellipsis,
                              ),
                            ),
                        ],
                        onChanged: (v) => setLocal(
                          () =>
                              chosen = services.firstWhere((s) => s.name == v),
                        ),
                      ),
                      const SizedBox(height: 18),
                      TextFormField(
                        controller: addr,
                        decoration: InputDecoration(
                          labelText: c.tr('映射到本机地址', 'Map to local address'),
                          hintText: '0.0.0.0:15000 / [::]:15000',
                        ),
                        validator: validMappingAddress,
                      ),
                      const SizedBox(height: 14),
                      Text(
                        c.tr(
                          '使用 0.0.0.0 或 [::] 监听所有网卡时，其他设备可通过这台电脑的 IP 和映射端口访问远端服务。请使用未被占用的端口。',
                          'Choose an unused port. When listening on 0.0.0.0 or [::], other devices can access the remote service using this computer’s IP and the mapped port.',
                        ),
                        style: TextStyle(fontSize: 11, height: 1.7),
                      ),
                    ],
                  ],
                ),
              ),
            ),
            actions: [
              TextButton(
                onPressed: () => Navigator.pop(ctx, false),
                child: Text(c.tr('取消', 'Cancel')),
              ),
              FilledButton(
                onPressed: fetching || chosen == null
                    ? null
                    : () {
                        if (form.currentState!.validate()) {
                          Navigator.pop(ctx, true);
                        }
                      },
                child: Text(c.tr('开始访问', 'Connect to service')),
              ),
            ],
          );
        },
      ),
    );
    if (yes == true && chosen != null) {
      await perform(
        () => c.gateway.openService(
          selected.key.isEmpty ? selected.name : selected.key,
          chosen!.name,
          addr.text.trim(),
        ),
        success: c.tr('服务映射已建立', 'Service forwarding established'),
      );
    }
    Future<void>.delayed(const Duration(milliseconds: 400), addr.dispose);
  }

  Future<void> serviceDetails(ActiveService s) async {
    await showDialog<void>(
      context: context,
      builder: (ctx) => AlertDialog(
        title: Text(c.tr('服务访问详情', 'Service details')),
        content: SizedBox(
          width: 460,
          child: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              detailLine(c.tr('服务', 'Services'), serviceLabel(s.name)),
              detailLine(c.tr('设备', 'Devices'), s.device),
              detailLine(c.tr('协议', 'Protocol'), s.protocol.toUpperCase()),
              detailLine(c.tr('本机地址', 'Local address'), s.local),
              detailLine(c.tr('远端地址', 'Remote address'), s.remote),
              const SizedBox(height: 12),
              infoBox(
                c.tr(
                  '请使用适合该服务的应用访问，例如浏览器、SSH 或游戏客户端。',
                  'Open the address in an appropriate application, such as a browser, SSH, or a game client.',
                ),
                Icons.info_outline,
              ),
            ],
          ),
        ),
        actions: [
          TextButton(
            onPressed: () =>
                copy(s.local, c.tr('本机访问地址', 'Local access address')),
            child: Text(c.tr('复制地址', 'Copy address')),
          ),
          TextButton(
            onPressed: () => Navigator.pop(ctx),
            child: Text(c.tr('关闭', 'Close')),
          ),
        ],
      ),
    );
  }

  Future<void> showTopology() => showDialog<void>(
    context: context,
    builder: (_) => _NetworkMap(controller: c),
  );

  Future<void> showAbout() => Navigator.of(context).push<void>(
    MaterialPageRoute(
      builder: (pageContext) => Scaffold(
        appBar: AppBar(title: Text(c.tr('关于我们', 'About us'))),
        body: Center(
          child: ConstrainedBox(
            constraints: const BoxConstraints(maxWidth: 640),
            child: ListView(
              padding: const EdgeInsets.all(20),
              children: [
                Card(
                  child: Padding(
                    padding: const EdgeInsets.all(20),
                    child: Column(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: [
                        Text(
                          'Gullix · v$gullixVersion',
                          style: Theme.of(pageContext).textTheme.titleLarge,
                        ),
                        const SizedBox(height: 10),
                        Text(
                          c.tr(
                            'Gullix（海鸥穿透）是面向个人设备的 P2P 网络项目，由 X140J 和 Gullord 两位独立开发者在业余时间维护。',
                            'Gullix is a peer-to-peer networking project for personal devices. Two independent developers, X140J and Gullord, maintain it in their spare time.',
                          ),
                        ),
                      ],
                    ),
                  ),
                ),
                const SizedBox(height: 16),
                Card(
                  clipBehavior: Clip.antiAlias,
                  child: Column(
                    children: [
                      ListTile(
                        leading: const Icon(Icons.support_agent_outlined),
                        title: Text(c.tr('提交工单', 'Submit a support ticket')),
                        subtitle: Text(
                          c.tr(
                            '填写官网表单并获取工单编号',
                            'Use the website form to get a ticket number',
                          ),
                        ),
                        trailing: const Icon(Icons.open_in_new, size: 18),
                        onTap: () =>
                            openWebAddress('https://2t2t.top/contact.html'),
                      ),
                      ListTile(
                        leading: const Icon(Icons.bug_report_outlined),
                        title: Text(
                          c.tr('技术支持 · X140J', 'Technical support · X140J'),
                        ),
                        subtitle: const Text('debug@2t2t.top'),
                        onTap: () => openWebAddress('mailto:debug@2t2t.top'),
                      ),
                      ListTile(
                        leading: const Icon(Icons.mail_outline),
                        title: Text(
                          c.tr('常规联系 · Gullord', 'General inquiries · Gullord'),
                        ),
                        subtitle: const Text('admin@2t2t.top'),
                        onTap: () => openWebAddress('mailto:admin@2t2t.top'),
                      ),
                    ],
                  ),
                ),
                const SizedBox(height: 16),
                Card(
                  clipBehavior: Clip.antiAlias,
                  child: Column(
                    children: [
                      ListTile(
                        leading: const Icon(Icons.forum_outlined),
                        title: Text(c.tr('用户社区', 'User community')),
                        trailing: const Icon(Icons.open_in_new, size: 18),
                        onTap: () =>
                            openWebAddress('https://2t2t.top/community/'),
                      ),
                      ListTile(
                        leading: const Icon(Icons.groups_outlined),
                        title: Text(c.tr('QQ 交流群', 'QQ group')),
                        subtitle: const Text('1095845545'),
                        trailing: const Icon(Icons.copy, size: 18),
                        onTap: () async {
                          await Clipboard.setData(
                            const ClipboardData(text: '1095845545'),
                          );
                          toast(c.tr('QQ 群号已复制', 'QQ group number copied'));
                        },
                      ),
                    ],
                  ),
                ),
                const SizedBox(height: 16),
                Card(
                  clipBehavior: Clip.antiAlias,
                  child: ListTile(
                    leading: const Icon(Icons.description_outlined),
                    title: Text(c.tr('开源许可', 'Open-source licenses')),
                    subtitle: const Text('GNU AGPL v3'),
                    trailing: const Icon(Icons.chevron_right),
                    onTap: () => showLicensePage(
                      context: pageContext,
                      applicationName: 'Gullix',
                      applicationVersion: gullixVersion,
                      applicationLegalese: c.tr(
                        'GNU Affero General Public License v3.0\n核心：X140J 及 Gullix 贡献者',
                        'GNU Affero General Public License v3.0\nCore: X140J and Gullix contributors',
                      ),
                    ),
                  ),
                ),
              ],
            ),
          ),
        ),
      ),
    ),
  );

  Future<void> checkForUpdates() async {
    final result = await showDialog<ReleaseInfo>(
      context: context,
      builder: (ctx) => _UpdateCheck(english: c.english),
    );
    if (result != null) await openWebAddress(ReleaseInfo.download.toString());
  }

  Future<void> openAndroidVpnSettings() async {
    try {
      await const MethodChannel(
        'top.gullix/runtime',
      ).invokeMethod<void>('openVpnSettings');
    } on PlatformException {
      toast(
        c.tr('请在 Android 系统设置中搜索「VPN」。', 'Search for VPN in Android Settings.'),
        error: true,
      );
    }
  }

  Future<void> toggleTun(bool enabled) async {
    final enabledMessage = c.tr(
      '已允许 TUN 组网，双方就绪后自动协商',
      'TUN enabled. Negotiation begins when both devices are ready.',
    );
    if (enabled && mobile) {
      await perform(
        () => c.gateway.setTunEnabled(true),
        success: enabledMessage,
      );
    } else if (enabled) {
      await confirmAction(
        c.tr('开启 TUN 模式组网？', 'Enable TUN networking?'),
        '${c.tr('连接设备后，请在双方设置中开启 TUN。虚拟地址可在设备详情中查看。', 'Connect the devices and enable TUN on both. The virtual address appears in device details.')}\n\n$tunPlatformRequirement',
        () => c.gateway.setTunEnabled(true),
        enabledMessage,
      );
    } else {
      await perform(
        () => c.gateway.setTunEnabled(false),
        success: c.tr(
          '已关闭 TUN 组网；设备连接和普通服务转发继续保持',
          'TUN disabled. Device connections and service forwarding remain active.',
        ),
      );
    }
  }

  Future<void> addTrustedNode() async {
    final key = TextEditingController(), label = TextEditingController();
    final form = GlobalKey<FormState>();
    final result = await showDialog<bool>(
      context: context,
      builder: (ctx) => AlertDialog(
        title: Text(c.tr('添加信任节点', 'Add trusted node')),
        content: SizedBox(
          width: 500,
          child: SingleChildScrollView(
            child: Form(
              key: form,
              child: Column(
                mainAxisSize: MainAxisSize.min,
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(
                    c.tr(
                      '保存对方的完整设备公钥，以便此设备自动接受它发来的连接请求。',
                      'Save the peer’s full public key to accept future connections from it automatically.',
                    ),
                    style: TextStyle(fontSize: 12, height: 1.8),
                  ),
                  const SizedBox(height: 16),
                  TextFormField(
                    controller: key,
                    maxLines: 2,
                    decoration: InputDecoration(
                      labelText: c.tr('对方设备公钥', 'Peer public key'),
                      hintText: c.tr(
                        '64 位十六进制公钥，非 GX1 激活 Key',
                        '64 hexadecimal characters. Use the device key, not the GX1 activation key.',
                      ),
                    ),
                    validator: (v) {
                      final k = (v ?? '').trim().toLowerCase();
                      if (!RegExp(r'^[a-f0-9]{64}$').hasMatch(k)) {
                        return c.tr(
                          '请输入完整的 64 位设备公钥',
                          'Enter the full 64-character device public key',
                        );
                      }
                      if (k == c.snapshot.publicKey) {
                        return c.tr(
                          '请添加对方的公钥，不能添加本机',
                          'Enter the other device’s public key',
                        );
                      }
                      return null;
                    },
                  ),
                  const SizedBox(height: 12),
                  TextFormField(
                    controller: label,
                    decoration: InputDecoration(
                      labelText: c.tr('节点备注（可选）', 'Node label (optional)'),
                      hintText: c.tr(
                        '例如：panda 的笔记本',
                        'Example: Panda’s laptop',
                      ),
                    ),
                    validator: (v) =>
                        RegExp(r'[\r\n\x00=]').hasMatch(v ?? '') ||
                            (v ?? '').startsWith('@lighthouse:')
                        ? c.tr(
                            '备注包含无效或保留内容',
                            'Label contains invalid or reserved text',
                          )
                        : null,
                  ),
                  const SizedBox(height: 12),
                  TextButton.icon(
                    onPressed: c.snapshot.publicKey.isEmpty
                        ? null
                        : () => copy(
                            c.snapshot.publicKey,
                            c.tr(
                              '本机公钥，请交给对方添加信任',
                              'Share this device’s public key with the other device',
                            ),
                          ),
                    icon: const Icon(Icons.copy, size: 16),
                    label: Text(
                      c.tr('复制本机公钥给对方', 'Copy this device’s public key'),
                    ),
                  ),
                  Text(
                    c.tr(
                      '这里只保存本机信任，不会自动连接，也不能替对方授权。',
                      'Trust is saved for this device. The peer controls its own connection settings.',
                    ),
                    style: TextStyle(fontSize: 12, height: 1.7),
                  ),
                ],
              ),
            ),
          ),
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(ctx),
            child: Text(c.tr('取消', 'Cancel')),
          ),
          FilledButton(
            onPressed: () {
              if (form.currentState!.validate()) Navigator.pop(ctx, true);
            },
            child: Text(c.tr('添加信任', 'Add trust')),
          ),
        ],
      ),
    );
    if (result == true) {
      await perform(
        () => c.gateway.trust(key.text.trim().toLowerCase(), label.text.trim()),
        success: c.tr(
          '已添加本机信任。请让对方也添加你的公钥，然后再连接',
          'Trust saved. Ask the other device to add your key before connecting.',
        ),
      );
    }
    Future<void>.delayed(const Duration(milliseconds: 400), () {
      key.dispose();
      label.dispose();
    });
  }

  Future<void> trustList() async {
    await showDialog<void>(
      context: context,
      builder: (ctx) => AlertDialog(
        title: Text(c.tr('信任的设备', 'Trusted devices')),
        content: SizedBox(
          width: 550,
          height: 300,
          child: ListenableBuilder(
            listenable: c,
            builder: (context, child) => ListView(
              children: [
                if (c.snapshot.trustedDevices.isEmpty &&
                    c.gateway.accountPeers.isEmpty)
                  empty(
                    c.tr('尚未添加信任设备', 'No trusted devices'),
                    c.tr(
                      '收到连接请求时，可以选择接受并信任。你也可以在这里手动添加设备。',
                      'Choose Accept and trust when a request arrives, or add a device here.',
                    ),
                    Icons.verified_user_outlined,
                  ),
                for (final entry in c.gateway.accountPeers.entries)
                  ListTile(
                    title: Text(entry.value),
                    subtitle: Text(shortKey(entry.key)),
                    trailing: accountPeerBadge(),
                  ),
                for (final entry in c.snapshot.trustedDevices.entries)
                  ListTile(
                    title: Text(
                      entry.value.isEmpty
                          ? c.tr('未命名设备', 'Unnamed device')
                          : entry.value,
                      style: const TextStyle(fontSize: 13),
                    ),
                    subtitle: Text(
                      shortKey(entry.key),
                      style: const TextStyle(fontSize: 11),
                    ),
                    trailing: IconButton(
                      tooltip: c.tr('撤销信任', 'Revoke trust'),
                      onPressed: c.busy
                          ? null
                          : () => confirmAction(
                              c.tr(
                                '撤销此设备的信任？',
                                'Revoke trust for this device?',
                              ),
                              c.tr(
                                '移除此公钥的手动授权。同账号设备仍按账号授权处理。已有连接可在设备页断开。',
                                'Remove manual trust for this key. Same-account devices keep their account trust. You can end existing connections in Devices.',
                              ),
                              () =>
                                  c.gateway.trust(entry.key, '', remove: true),
                              c.tr('已撤销设备信任', 'Device trust revoked'),
                            ),
                      icon: const Icon(Icons.delete_outline, size: 19),
                    ),
                  ),
              ],
            ),
          ),
        ),
        actions: [
          FilledButton.icon(
            onPressed: c.connected && !c.busy ? addTrustedNode : null,
            icon: const Icon(Icons.add, size: 16),
            label: Text(c.tr('添加信任节点', 'Add trusted node')),
          ),
          TextButton(
            onPressed: () => Navigator.pop(ctx),
            child: Text(c.tr('关闭', 'Close')),
          ),
        ],
      ),
    );
  }
}
