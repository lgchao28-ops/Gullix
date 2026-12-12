import 'dart:async';
import 'dart:convert';
import 'dart:developer' as developer;
import 'dart:io';
import 'dart:typed_data';

import 'package:file_picker/file_picker.dart';
import 'package:flutter/services.dart';
import 'package:grpc/grpc.dart';
import 'package:path_provider/path_provider.dart';
import 'package:shared_preferences/shared_preferences.dart';

import '../generated/core_grpc/core_api.pbgrpc.dart' as rpc;
import 'models.dart';
import 'lighthouse_health.dart';

part 'lighthouse_native.dart';

CoreGateway createGateway() => NativeGateway();

class NativeGateway with LighthouseManagement implements CoreGateway {
  NativeGateway({
    this.directoryOverride,
    this.requireActivation = true,
    this.enableLighthouses = true,
    this.lighthousePoolOverride,
  });
  static const _runtime = MethodChannel('top.gullix/runtime');
  final bool enableLighthouses;
  // Process integration tests inject a local pool; no user-facing override.
  @override
  final List<LighthouseStatus>? lighthousePoolOverride;
  final bool requireActivation;
  bool _activated = false;
  String _accountName = '';
  String _devicePublicKey = '';
  bool _accountVerified = false;
  Map<String, String> _accountPeers = const {};
  DateTime? _accountPeersUntil, _nextAccountPeersRefresh;
  int _accountRevision = 0;
  @override
  bool get activated => _activated || !requireActivation;
  @override
  String get accountName => _accountName;
  @override
  String get diagnosticPublicKey => _devicePublicKey;
  @override
  Map<String, String> get accountPeers =>
      _accountPeersUntil?.isAfter(DateTime.now()) == true
      ? _accountPeers
      : const {};
  final String? directoryOverride;
  String _directory = '';
  bool _initialized = false, _subscribed = false, _disposed = false;
  Process? _process;
  Process? _stoppingProcess;
  bool _stoppedIntentionally = false;
  ClientChannel? _channel;
  rpc.CoreEngineClient? _client;
  final _events = StreamController<CoreEvent>.broadcast();
  final List<StreamSubscription<dynamic>> _subscriptions = [];
  StreamController<rpc.Decision>? _approvalDecisions;
  StreamSubscription<rpc.ConnEvent>? _approvalSubscription;
  bool _approvalUnsupported = false;
  String _ipcKey = '';
  @override
  bool get demo => false;
  @override
  bool get initialized => _initialized;
  @override
  bool get ownsProcess => _process != null;
  @override
  String get dataDirectory => _directory;
  @override
  Stream<CoreEvent> get events => _events.stream;
  @override
  Future<void> discover() async {
    final prefs = await SharedPreferences.getInstance();
    final basePath =
        directoryOverride ?? (await getApplicationSupportDirectory()).path;
    _directory =
        directoryOverride ??
        prefs.getString('dataDirectory') ??
        '$basePath${Platform.pathSeparator}Gullix';
    _initialized = await File('$_directory/config/core.ini').exists();
    if (_initialized) {
      try {
        final config = _parseIni(
          await File('$_directory/config/core.ini').readAsString(),
        );
        _devicePublicKey = config['KeyConfig']?['PublicKey'] ?? '';
      } on Exception {
        _devicePublicKey = '';
      }
    }
    await _discoverAccount();
    await loadLighthouseConfiguration();
  }

  Future<void> _discoverAccount() async {
    _clearAccountPeers();
    _activated = false;
    _accountVerified = false;
    _accountName = '';
    try {
      final data =
          jsonDecode(
                await File('$_directory/config/account.json').readAsString(),
              )
              as Map<String, dynamic>;
      _activated = (data['token'] as String? ?? '').length == 64;
      _accountName = _activated ? data['username'] as String? ?? '' : '';
    } catch (_) {}
  }

  void _clearAccountPeers() {
    _accountRevision++;
    _accountPeers = const {};
    _accountPeersUntil = null;
    _nextAccountPeersRefresh = null;
  }

  @override
  Future<bool> refreshAccountPeers() async {
    final now = DateTime.now();
    if (_disposed ||
        !_activated ||
        _nextAccountPeersRefresh?.isAfter(now) == true) {
      return false;
    }
    _nextAccountPeersRefresh = now.add(const Duration(seconds: 30));
    final revision = _accountRevision;
    final directory = _directory;
    try {
      final result = await Process.run(
        await _binary('gullix-init'),
        ['--dir', directory, '--account', 'peers'],
        stdoutEncoding: utf8,
        stderrEncoding: utf8,
      );
      if (_disposed || revision != _accountRevision) return false;
      if (result.exitCode == 3) {
        _accountPeers = const {};
        _accountPeersUntil = null;
        return true;
      }
      if (result.exitCode != 0) return false;
      final data = jsonDecode(result.stdout as String);
      if (data is! Map<String, dynamic> ||
          data.values.any((value) => value is! String)) {
        return false;
      }
      _accountPeers = Map.unmodifiable(data.cast<String, String>());
      _accountPeersUntil = DateTime.now().add(const Duration(seconds: 90));
      return true;
    } on Exception {
      return false;
    }
  }

  Future<void> _accountAction(String action, {String? key}) async {
    final process = await Process.start(await _binary('gullix-init'), [
      '--dir',
      _directory,
      '--account',
      action,
    ], runInShell: false);
    final output = process.stdout.transform(utf8.decoder).join();
    final errors = process.stderr.transform(utf8.decoder).join();
    if (key != null) process.stdin.write(key);
    await process.stdin.close();
    final exit = await process.exitCode;
    final result = await output;
    final failure = await errors;
    if (exit != 0) {
      _accountVerified = false;
      if (failure.contains('解绑') ||
          failure.contains('尚未激活') ||
          failure.contains('不可用')) {
        _activated = false;
        _accountName = '';
        _clearAccountPeers();
      }
      throw StateError(
        failure.trim().isEmpty ? '官网认证未完成，请稍后重试' : failure.trim(),
      );
    }
    final data = jsonDecode(result) as Map<String, dynamic>;
    final publicKey = data['publicKey'] as String? ?? '';
    final username = data['username'] as String? ?? '';
    _activated = publicKey.isNotEmpty && publicKey == _devicePublicKey && username.isNotEmpty;
    _accountName = _activated ? username : '';
    _accountVerified = _activated;
  }

  @override
  Future<void> activate(String key) async {
    if (!_initialized) throw StateError('请先创建本机身份');
    await _accountAction('activate', key: key.trim());
    _clearAccountPeers();
  }

  Map<String, Map<String, String>> _parseIni(String text) {
    final sections = <String, Map<String, String>>{};
    var section = '';
    for (final raw in const LineSplitter().convert(text)) {
      final line = raw.trim();
      if (line.isEmpty || line.startsWith('#') || line.startsWith(';')) {
        continue;
      }
      if (line.startsWith('[') && line.endsWith(']')) {
        section = line.substring(1, line.length - 1);
        continue;
      }
      final at = line.indexOf('=');
      if (at < 1) continue;
      var value = line.substring(at + 1).trim();
      if (value.length >= 2 &&
          ((value.startsWith('"') && value.endsWith('"')) ||
              (value.startsWith("'") && value.endsWith("'")))) {
        value = value.substring(1, value.length - 1);
      }
      (sections[section] ??= {})[line.substring(0, at).trim()] = value;
    }
    return sections;
  }

  Future<void> _attach() async {
    if (!_initialized) throw StateError('尚未创建本机身份，请先开始使用');
    if (requireActivation && !_accountVerified) {
      await _accountAction('check');
    }
    final config = _parseIni(
      await File('$_directory/config/core.ini').readAsString(),
    );
    final key = config['KeyConfig']?['PassKey'] ?? '';
    if (key.isEmpty) throw StateError('本地通信密钥为空，配置需要修复');
    final endpoint =
        config['CommonConfig']?['CoreGRPCAddr'] ?? '127.0.0.1:9000';
    final split = endpoint.lastIndexOf(':');
    if (split < 1) throw StateError('控制接口地址无效');
    final host = endpoint
        .substring(0, split)
        .replaceAll('[', '')
        .replaceAll(']', '');
    if (host != 'localhost' &&
        !(InternetAddress.tryParse(host)?.isLoopback ?? false)) {
      throw StateError('仅允许连接本机回环控制接口');
    }
    final cert = File('$_directory/config/control-cert.pem');
    if (!await cert.exists()) throw StateError('核心尚未启动，未找到本地控制证书');
    await _closeChannel();
    _channel = ClientChannel(
      host,
      port: int.parse(endpoint.substring(split + 1)),
      options: ChannelOptions(
        credentials: ChannelCredentials.secure(
          certificates: await cert.readAsBytes(),
        ),
      ),
    );
    _client = rpc.CoreEngineClient(
      _channel!,
      options: CallOptions(
        timeout: const Duration(seconds: 20),
        metadata: {'x-gullix-key': key},
      ),
    );
    try {
      await _client!.getViewInfo(
        rpc.NullRequest(),
        options: CallOptions(timeout: const Duration(seconds: 1)),
      );
    } catch (_) {
      await _closeChannel();
      rethrow;
    }
    _ipcKey = key;
    _subscribe(key);
    _subscribeApprovals();
  }

  void _subscribe(String key) {
    if (_subscribed) return;
    _subscribed = true;
    final options = CallOptions(
      timeout: const Duration(days: 1),
      metadata: {'x-gullix-key': key},
    );
    void failed(Object e) {
      _subscribed = false;
      if (e is GrpcError &&
          (e.code == StatusCode.cancelled ||
              e.code == StatusCode.unavailable ||
              e.code == StatusCode.deadlineExceeded)) {
        return;
      }
      if (!_disposed) _events.add(CoreEvent(AppError.describe(e), error: true));
    }

    _subscriptions.add(
      _client!
          .subscribeCurrentSpeed(
            rpc.SubscribeConnectRequest(),
            options: options,
          )
          .listen(
            (s) {
              _events.add(
                CoreEvent('', up: s.up.toDouble(), down: s.down.toDouble()),
              );
            },
            onError: failed,
            onDone: () {
              _subscribed = false;
            },
          ),
    );
    _subscriptions.add(
      _client!
          .subscribeCoreMsg(rpc.SubscribeConnectRequest(), options: options)
          .listen((s) {
            _events.add(CoreEvent(s.message, error: s.level >= 3));
          }, onError: failed),
    );
    _subscriptions.add(
      _client!
          .subscribeConnect(rpc.SubscribeConnectRequest(), options: options)
          .listen((s) {
            _events.add(
              CoreEvent('${s.info.name} ${s.isConnect ? '已连接' : '已断开'}'),
            );
          }, onError: failed),
    );
    _subscriptions.add(
      _client!
          .subscribeForward(rpc.SubscribeConnectRequest(), options: options)
          .listen((s) {
            _events.add(CoreEvent('${s.isStart ? '已建立' : '已停止'}服务转发'));
          }, onError: failed),
    );
  }

  void _subscribeApprovals() {
    if (_approvalDecisions != null || _approvalUnsupported) return;
    final decisions = StreamController<rpc.Decision>();
    _approvalDecisions = decisions;
    void ended() {
      if (!identical(_approvalDecisions, decisions)) return;
      _approvalDecisions = null;
      _approvalSubscription = null;
      unawaited(decisions.close());
      if (!_disposed) _events.add(const CoreEvent('', approvalsReset: true));
    }

    // A null timeout requires a separate stub because call options inherit the
    // regular unary deadline from `api`.
    final approvalClient = rpc.CoreEngineClient(
      _channel!,
      options: CallOptions(metadata: {'x-gullix-key': _ipcKey}),
    );
    _approvalSubscription = approvalClient
        .bindConnectEvent(decisions.stream)
        .listen(
          (event) {
            if (event.corrId.isEmpty || _disposed) return;
            if (event.closed) {
              _events.add(CoreEvent('', closedRequestId: event.corrId));
            } else {
              _events.add(
                CoreEvent(
                  '',
                  request: ConnectionRequest(
                    event.corrId,
                    event.connId,
                    event.meta['name'] ?? event.connId,
                    event.remoteAddr,
                    DateTime.fromMillisecondsSinceEpoch(
                      event.expiresAtUnixMs.toInt(),
                    ),
                  ),
                ),
              );
            }
          },
          onError: (Object error) {
            if (error is GrpcError && error.code == StatusCode.unimplemented) {
              _approvalUnsupported = true;
            }
            ended();
          },
          onDone: ended,
          cancelOnError: true,
        );
  }

  @override
  rpc.CoreEngineClient get api {
    if (_client == null) throw StateError('本地核心未连接');
    return _client!;
  }

  @override
  Future<String?> coreVersion() async {
    const timeout = Duration(seconds: 2);
    final client = _client;
    if (client != null) {
      try {
        final response = await client.getVersion(
          rpc.NullRequest(),
          options: CallOptions(timeout: timeout),
        );
        final version = response.version.trim();
        return version.isEmpty ? null : version;
      } on GrpcError catch (error) {
        if (error.code == StatusCode.unimplemented) return null;
        rethrow;
      }
    }

    final process = await Process.start(await _binary('gullix-core'), [
      '--version',
    ]);
    try {
      final (exitCode, output, _, _) = await (
        process.exitCode,
        process.stdout
            .transform(const Utf8Decoder(allowMalformed: true))
            .join(),
        process.stderr.drain<void>(),
        process.stdin.close(),
      ).wait.timeout(timeout);
      if (exitCode != 0) return null;
      return RegExp(r'^Gullix-core (\S+) \(').firstMatch(output)?.group(1);
    } on TimeoutException {
      process.kill();
      return null;
    }
  }

  @override
  Future<CoreSnapshot> refresh() async {
    // Android only attaches to the subprocess this app started. Polling before
    // starting it would repeatedly retry a stale socket from the last run.
    if (Platform.isAndroid && _process == null) throw const CoreIdle();
    try {
      if (_client == null || !_subscribed) await _attach();
      _stoppedIntentionally = false;
      _subscribeApprovals();
      final config = await api.getCoreConfig(rpc.GetCoreConfigRequest());
      if (!config.success) throw StateError('无法读取核心配置');
      final devices = await api.getAllConnections(
        rpc.GetAllConnectionsRequest(),
      );
      final active = await api.getOnForwardServers(
        rpc.GetOnForwardServersRequest(),
      );
      final published = await api.getMyForwardServers(rpc.NullRequest());
      final network = await api.getViewInfo(rpc.NullRequest());
      var preferIPv6 = false;
      try {
        preferIPv6 = (await api.getDiscoveryPreferences(
          rpc.NullRequest(),
        )).preferIPv6;
      } on GrpcError catch (e) {
        if (e.code != StatusCode.unimplemented) rethrow;
      }
      if (enableLighthouses) {
        unawaited(maintainLighthouses(config.data.publicKey));
      }
      return CoreSnapshot(
        name: config.data.name,
        tunEnabled:
            config.data.tunOn &&
            (!Platform.isAndroid ||
                await _runtime.invokeMethod<bool>('isVpnReady') == true),
        preferIPv6: preferIPv6,
        networkSummary: network.network,
        publicKey: config.data.publicKey,
        trusted: Map.of(config.data.whitelist),
        lighthouses: lighthouseStatuses,
        devices: devices.list
            .where(
              (d) => !(config.data.whitelist[d.publicKey] ?? '').startsWith(
                '@lighthouse:',
              ),
            )
            .map(
              (d) => Device(
                name: d.name,
                key: d.publicKey,
                address: d.addr,
                status: d.status,
                tun: d.tunAddr,
                services: d.forwardNum,
                since: d.connectTime,
                delay: d.delay,
                relayKey: d.relayPublicKey,
              ),
            )
            .toList(),
        published: published.list.map(_published).toList(),
        active: active.list
            .map(
              (s) => ActiveService(
                s.name,
                s.targetName,
                s.master ? s.rAddr : s.lAddr,
                s.master ? s.lAddr : s.rAddr,
                s.proto,
                !s.master,
                deviceKey: s.targetPublicKey,
              ),
            )
            .toList(),
      );
    } catch (e) {
      await _closeChannel();
      if (_stoppedIntentionally) throw const CoreIdle();
      if (Platform.isAndroid) {
        if (_process == null) throw const CoreIdle();
        if (e is GrpcError) {
          if (e.code == StatusCode.deadlineExceeded ||
              e.code == StatusCode.unavailable) {
            throw const CoreCommunicationError();
          }
        }
      }
      rethrow;
    }
  }

  PublishedService _published(rpc.ForwardServerDTO s) =>
      PublishedService(s.name, s.lAddr, s.proto, s.notice);
  Future<String> _binary(String name) async {
    if (Platform.isAndroid) {
      final directory = await _runtime.invokeMethod<String>(
        'nativeLibraryDirectory',
      );
      final binary = 'lib${name.replaceAll('-', '_')}.so';
      final file = File('$directory/$binary');
      if (directory != null && await file.exists()) return file.path;
      throw StateError('缺少 Android 核心文件 $binary，请检查 APK');
    }
    final exe = File(Platform.resolvedExecutable).parent.path;
    final binary = Platform.isWindows ? '$name.exe' : name;
    for (final path in [
      '$exe/runtime/$binary',
      '$exe/../Resources/runtime/$binary',
      '${Directory.current.path}/runtime/$binary',
    ]) {
      if (await File(path).exists()) return File(path).absolute.path;
    }
    throw StateError('缺少 $binary，请检查安装包的 runtime 目录');
  }

  @override
  Future<void> createIdentity(String name) async {
    if (_initialized) throw StateError('已有身份，拒绝覆盖');
    final binary = await _binary('gullix-init');
    await Directory(_directory).create(recursive: true);
    final result = await Process.run(binary, [
      '--dir',
      _directory,
      '--name',
      name,
    ], runInShell: false);
    if (result.exitCode != 0) throw StateError(result.stderr.toString().trim());
    _initialized = await File('$_directory/config/core.ini').exists();
    if (!_initialized) throw StateError('身份初始化未完成');
  }

  @override
  Future<void> chooseExisting() async {
    final path = await FilePicker.getDirectoryPath(
      dialogTitle: '选择包含 config/core.ini 的 Gullix 数据目录',
    );
    if (path == null) throw StateError('未选择数据目录');
    if (!await File('$path/config/core.ini').exists()) {
      throw StateError('此目录中没有 config/core.ini');
    }
    if (_process != null) throw StateError('请先停止本客户端启动的核心');
    await _closeChannel();
    _directory = path;
    _initialized = true;
    try {
      final config = _parseIni(
        await File('$path/config/core.ini').readAsString(),
      );
      _devicePublicKey = config['KeyConfig']?['PublicKey'] ?? '';
    } on Exception {
      _devicePublicKey = '';
    }
    await _discoverAccount();
    await loadLighthouseConfiguration();
    final prefs = await SharedPreferences.getInstance();
    await prefs.setString('dataDirectory', path);
  }

  @override
  Future<void> start() async {
    _stoppedIntentionally = false;
    if (!_initialized) throw StateError('请先创建或选择本机身份');
    if (requireActivation) await _accountAction('check');
    if (!Platform.isAndroid) {
      try {
        await _attach();
        return;
      } catch (_) {}
    }
    if (_process != null) throw StateError('核心进程仍在运行，请查看日志或先停止核心');
    final restoreVpn =
        Platform.isAndroid &&
        _parseIni(
              await File('$_directory/config/core.ini').readAsString(),
            )['TunConfig']?['On']?.toLowerCase() ==
            'true';
    final process = await Process.start(
      await _binary('gullix-core'),
      [
        '--data-dir',
        _directory,
        '--no-pause',
        if (Platform.isAndroid || Platform.isMacOS) '--managed',
      ],
      workingDirectory: _directory,
      environment: const {'GULLIX_DIAGNOSTIC_EVENTS': '1'},
      runInShell: false,
      mode: ProcessStartMode.normal,
    );
    _process = process;
    // Drain both pipes; raw process text may contain sensitive operational data.
    final ready = Completer<bool>();
    if (Platform.isAndroid) {
      process.stdout
          .transform(const Utf8Decoder(allowMalformed: true))
          .transform(const LineSplitter())
          .listen((line) {
            if (line == 'GULLIX_CORE_READY' && !ready.isCompleted) {
              ready.complete(true);
            }
          });
    } else {
      process.stdout.drain<void>();
    }
    const marker = 'GULLIX_DIAGNOSTIC ';
    process.stderr
        .transform(const Utf8Decoder(allowMalformed: true))
        .transform(const LineSplitter())
        .listen((line) {
          if (!_disposed &&
              line.length <= marker.length + 120 &&
              line.startsWith(marker)) {
            _events.add(
              CoreEvent('', diagnosticSource: line.substring(marker.length)),
            );
          }
        });
    process.exitCode.then((code) {
      if (!ready.isCompleted) ready.complete(false);
      if (identical(_process, process)) {
        _process = null;
        if (!_disposed) {
          final unexpected = code != 0 && !identical(_stoppingProcess, process);
          _events.add(
            CoreEvent(
              '本地核心已退出，代码 $code',
              error: unexpected,
              unexpectedExit: unexpected,
            ),
          );
        }
      }
      if (identical(_stoppingProcess, process)) _stoppingProcess = null;
    });
    if (Platform.isAndroid) {
      try {
        if (!await ready.future.timeout(const Duration(seconds: 12))) {
          throw StateError('核心启动失败，请查看活动日志');
        }
        await _attach();
      } on TimeoutException catch (e) {
        developer.log(
          'Core did not announce readiness',
          name: 'gullix.core',
          error: e,
        );
        await _stopFailedStart(process);
        throw const CoreStartTimeout();
      } on GrpcError catch (e) {
        developer.log(
          'Core IPC did not become ready',
          name: 'gullix.core',
          error: e,
        );
        await _stopFailedStart(process);
        throw const CoreStartTimeout();
      } catch (_) {
        await _stopFailedStart(process);
        rethrow;
      }
      if (restoreVpn) {
        try {
          await _startAndroidVpn(requestPermission: false);
        } on AndroidVpnError catch (e) {
          developer.log(
            'VPN could not be restored',
            name: 'gullix.vpn',
            error: e,
          );
        }
      }
      return;
    }
    Object? last;
    for (var i = 0; i < 30; i++) {
      await Future<void>.delayed(const Duration(milliseconds: 250));
      if (_process == null) throw StateError('核心启动失败，请查看数据目录中的 logs/core.log');
      try {
        await _attach();
        return;
      } catch (e) {
        last = e;
      }
    }
    developer.log(
      'Core IPC did not become ready',
      name: 'gullix.core',
      error: last,
    );
    throw const CoreStartTimeout();
  }

  Future<void> _stopFailedStart(Process process) async {
    _stoppingProcess = process;
    await process.stdin.close();
    await process.exitCode.timeout(
      const Duration(seconds: 2),
      onTimeout: () {
        process.kill();
        return -1;
      },
    );
  }

  @override
  Future<void> stop() async {
    final process = _process;
    if (process == null) throw StateError('此核心由其他程序启动，请在启动它的程序中关闭');
    _stoppedIntentionally = true;
    _stoppingProcess = process;
    try {
      await _cancelSubscriptions();
      await api.closeCore(
        rpc.GetAllConnectionsRequest(),
        options: CallOptions(timeout: const Duration(milliseconds: 650)),
      );
    } catch (_) {}
    try {
      await process.exitCode.timeout(const Duration(milliseconds: 1250));
    } on TimeoutException {
      process.kill();
      await process.exitCode.timeout(const Duration(milliseconds: 500));
    }
    _process = null;
    await _closeChannel();
    if (Platform.isAndroid) await _runtime.invokeMethod<void>('stopVpn');
  }

  @override
  Future<void> restart() async {
    if (_process != null) {
      await stop();
    } else if (_client != null) {
      throw StateError('独立运行的核心请在原程序中重启');
    }
    await start();
  }

  void _check(rpc.BaseResponse response) {
    if (!response.success) {
      throw StateError(
        response.message.isEmpty ? '核心拒绝了此操作' : response.message,
      );
    }
  }

  @override
  Future<void> connectAddress(String address, {String? expectedKey}) =>
      _connectTarget(address, expectedKey: expectedKey);

  @override
  Future<void> connectKey(String key) => _connectTarget(key);

  Future<void> _connectTarget(String target, {String? expectedKey}) async {
    try {
      if (expectedKey != null) {
        final capabilities = await api.getViewInfo(rpc.NullRequest());
        if (!capabilities.supportsPinnedAddressFallback) {
          throw StateError('本地核心版本过旧，请退出旧客户端并安装新版 Gullix。');
        }
      }
      _check(
        await api.connect(
          rpc.ConnectRequest(target: target, expectedPeerKey: expectedKey),
          options: CallOptions(timeout: const Duration(minutes: 3)),
        ),
      );
    } on GrpcError catch (e) {
      if (e.code != StatusCode.unimplemented) rethrow;
      throw StateError('本地核心版本过旧，请退出旧客户端并安装新版 Gullix。');
    }
  }

  @override
  Future<void> trust(String key, String label, {bool remove = false}) async {
    _check(
      await api.trustPeer(
        rpc.TrustPeerRequest(publicKey: key, label: label, remove: remove),
      ),
    );
  }

  @override
  Future<void> respondToConnection(
    String id, {
    required bool allow,
    bool trust = false,
  }) async {
    final decisions = _approvalDecisions;
    if (decisions == null || decisions.isClosed) {
      throw StateError('接入审批已断开');
    }
    decisions.add(
      rpc.Decision(corrId: id, allow: allow, write: allow && trust),
    );
  }

  @override
  Future<Map<String, String>> blacklist() async =>
      Map.of((await api.getPeerBlacklist(rpc.NullRequest())).peers);

  @override
  Future<void> setPeerBlock(
    String key,
    String label, {
    bool remove = false,
    bool temporary = false,
  }) async {
    _check(
      await api.setPeerBlock(
        rpc.SetPeerBlockRequest(
          publicKey: key,
          label: label,
          remove: remove,
          temporary: temporary,
        ),
      ),
    );
  }

  @override
  Future<PeerTraffic?> peerTraffic(String key) async {
    try {
      final data = await api.getPeerTraffic(
        rpc.PeerTrafficRequest(publicKey: key),
      );
      return PeerTraffic(
        data.bytesSent.toInt(),
        data.bytesReceived.toInt(),
        data.lossRate,
      );
    } on GrpcError catch (e) {
      if (e.code != StatusCode.notFound && e.code != StatusCode.unimplemented) {
        rethrow;
      }
      return null;
    }
  }

  @override
  Future<void> deviceAction(String name, String action) async {
    final request = rpc.GetInfoByNameRequest(
      name: action == 'exit' ? 'exit:$name' : name,
    );
    final response = switch (action) {
      'disconnect' => await api.disconnectInfoByName(request),
      'reconnect' => await api.connect(
        rpc.ConnectRequest(target: name),
        options: CallOptions(timeout: const Duration(minutes: 3)),
      ),
      'remove' => await api.removeInfoByName(request),
      'tun' => await api.startTunMode(request),
      'exit' => await api.startTunMode(request),
      _ => throw StateError('未知设备操作'),
    };
    _check(response);
  }

  @override
  Future<List<PublishedService>> remoteServices(String name) async {
    final result = await api.getInfoForwards(
      rpc.GetInfoByNameRequest(name: name),
    );
    if (!result.success) throw StateError('无法读取远端服务');
    return result.list.map(_published).toList();
  }

  @override
  Future<void> publish(
    String ip,
    String protocol,
    String port,
    String note,
  ) async {
    _check(
      await api.setNewForward(
        rpc.SetNewForwardRequest(
          iP: ip,
          proto: protocol,
          ports: [port],
          notice: note,
        ),
      ),
    );
  }

  @override
  Future<void> deletePublished(String name) async {
    _check(
      await api.deleteForward(
        rpc.DeleteForwardServerRequest(forwardName: [name]),
      ),
    );
  }

  @override
  Future<void> openService(String device, String name, String address) async {
    _check(
      await api.openForward(
        rpc.OpenForwardRequest(
          targetName: device,
          forwardName: name,
          listenAddr: address,
        ),
      ),
    );
  }

  @override
  Future<void> closeService(String device, String name) async {
    _check(
      await api.stopOnForwardServer(
        rpc.StopOnForwardServerRequest(infoName: device, forwardName: name),
      ),
    );
  }

  @override
  Future<void> saveName(String name) async {
    final result = await api.getCoreConfig(rpc.GetCoreConfigRequest());
    if (!result.success) throw StateError('无法读取配置');
    final config = result.data.deepCopy()..name = name;
    _check(await api.updateConfig(rpc.UpdateConfigRequest(data: config)));
  }

  Future<bool> _startAndroidVpn({required bool requestPermission}) async {
    try {
      return await _runtime.invokeMethod<bool>('startVpn', {
            'dataDirectory': _directory,
            'requestPermission': requestPermission,
          }) ==
          true;
    } on PlatformException catch (e) {
      developer.log('Android VPN startup failed', name: 'gullix.vpn', error: e);
      throw AndroidVpnError(switch (e.code) {
        'vpn_permission_required' => AndroidVpnFailure.permissionRequired,
        'vpn_restricted' => AndroidVpnFailure.restricted,
        'vpn_prompt_unavailable' => AndroidVpnFailure.promptUnavailable,
        _ => AndroidVpnFailure.serviceUnavailable,
      });
    }
  }

  @override
  Future<void> setTunEnabled(bool enabled) async {
    if (Platform.isAndroid &&
        enabled &&
        !await _startAndroidVpn(requestPermission: true)) {
      throw const AndroidVpnError(AndroidVpnFailure.permissionRequired);
    }
    try {
      final result = await api.getCoreConfig(rpc.GetCoreConfigRequest());
      if (!result.success) throw StateError('无法读取配置');
      final config = result.data.deepCopy()..tunOn = enabled;
      _check(
        await api.updateConfig(
          rpc.UpdateConfigRequest(data: config),
          options: Platform.isMacOS && enabled
              ? CallOptions(timeout: const Duration(seconds: 125))
              : null,
        ),
      );
    } catch (_) {
      if (Platform.isAndroid && enabled) {
        await _runtime.invokeMethod<void>('stopVpn');
      }
      rethrow;
    }
    if (Platform.isAndroid && !enabled) {
      await _runtime.invokeMethod<void>('stopVpn');
    }
  }

  @override
  Future<void> setPreferIPv6(bool enabled) async {
    _check(
      await api.setDiscoveryPreferences(
        rpc.DiscoveryPreferences(preferIPv6: enabled),
      ),
    );
    _lastLighthouseProbe = DateTime(2000);
  }

  @override
  Future<List<PeerHistory>> connectionHistory(CoreSnapshot snapshot) async {
    if (snapshot.publicKey.isEmpty) return [];
    final history = File('$_directory/tmp/jetty_nat_history.jsonl');
    if (!await history.exists()) return [];
    final file = await history.open();
    try {
      final length = await file.length();
      const maxBytes = 256 * 1024;
      final offset = length > maxBytes ? length - maxBytes : 0;
      await file.setPosition(offset);
      final lines = const LineSplitter().convert(
        utf8.decode(await file.read(length - offset), allowMalformed: true),
      );
      final seen = <String>{
        snapshot.publicKey,
        ...snapshot.lighthouses.map((site) => site.publicKey),
      };
      final trusted = snapshot.trustedDevices;
      final entries = <PeerHistory>[];
      for (final line
          in (offset > 0 ? lines.skip(1).toList() : lines).reversed) {
        Object? value;
        try {
          value = jsonDecode(line);
        } on FormatException {
          continue;
        }
        if (value is! Map || value['status'] != 'Online') continue;
        final key = value['public_key'];
        final date = value['connect_time'];
        if (key is! String || date is! String || !trusted.containsKey(key)) {
          continue;
        }
        final time = DateTime.tryParse(date);
        if (time == null || !seen.add(key)) continue;
        final name = value['node_id'];
        entries.add(
          PeerHistory(
            key,
            name is String && name.isNotEmpty ? name : key,
            time,
          ),
        );
        if (entries.length == 100) break;
      }
      return entries;
    } finally {
      await file.close();
    }
  }

  @override
  Future<NetworkTopology> topology() async {
    final result = await api.getLocalTopology(
      rpc.NullRequest(),
      options: CallOptions(timeout: const Duration(seconds: 5)),
    );
    return NetworkTopology(
      result.nodes.map((key, value) => MapEntry(key, List.of(value.peers))),
      result.nodes.map((key, value) => MapEntry(key, Map.of(value.relay))),
      result.partial,
      nat: {
        for (final entry in result.nodes.entries)
          if (entry.value.hasDiagnostic())
            entry.key: NatObservation(
              entry.value.diagnostic.state,
              entry.value.diagnostic.mapping,
              entry.value.diagnostic.filtering,
              DateTime.tryParse(entry.value.diagnostic.checkedAt),
            ),
      },
    );
  }

  Future<void> _cancelSubscriptions() async {
    final approvals = _approvalSubscription;
    final decisions = _approvalDecisions;
    _approvalSubscription = null;
    _approvalDecisions = null;
    _approvalUnsupported = false;
    _ipcKey = '';
    if (decisions != null) unawaited(decisions.close());
    if (approvals != null) {
      await approvals.cancel();
      if (!_disposed) _events.add(const CoreEvent('', approvalsReset: true));
    }
    _subscribed = false;
    final subscriptions = List.of(_subscriptions);
    _subscriptions.clear();
    await Future.wait(subscriptions.map((s) => s.cancel()));
  }

  Future<void> _closeChannel() async {
    await _cancelSubscriptions();
    await _channel?.shutdown();
    _channel = null;
    _client = null;
  }

  @override
  Future<void> dispose() async {
    if (_disposed) return;
    _disposed = true;
    if (_process != null) await stop();
    await _closeChannel();
    await _events.close();
  }
}

class AppError {
  static String describe(Object error) {
    if (error is GrpcError) return error.message ?? '本地核心通信失败';
    return error.toString();
  }
}
