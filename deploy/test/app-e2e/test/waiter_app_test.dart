// The waiter app's part of the end-to-end visit (GOO-50, deploy/test/e2e.sh):
// goomcafe-app's own connection, HttpWaiterApi, serves table 2 of the branch
// that the visit's first part made, over HTTPS with Caddy's certificate
// checked. e2e.sh sets:
//
//   GOOMCAFE_E2E_SERVER  https://localhost:8443
//   GOOMCAFE_E2E_CA      Caddy's root certificate
//   GOOMCAFE_E2E_JSON    what the first part wrote: the waiter, table 2, the menu
import 'dart:convert';
import 'dart:io';
import 'dart:math';

import 'package:flutter_test/flutter_test.dart';
import 'package:goomcafe_app/data/http_waiter_api.dart';
import 'package:goomcafe_app/data/models.dart';
import 'package:http/io_client.dart';

final env = Platform.environment;
final server = env['GOOMCAFE_E2E_SERVER'] ?? '';

/// An HttpClient that trusts Caddy's root alone.
HttpClient trusting() =>
    HttpClient(context: SecurityContext(withTrustedRoots: false)..setTrustedCertificates(env['GOOMCAFE_E2E_CA'] ?? ''));

/// A guest's phone: the cookie that opening the sticker gives it.
class Guest {
  Guest._(this.cookie);
  final String cookie;

  static Future<Guest> join(String sticker) async {
    final req = await trusting().postUrl(Uri.parse('$server/api/v1/guest/tables/$sticker/join'));
    final res = await req.close();
    await res.drain<void>();
    expect(res.statusCode, 200, reason: 'opening the sticker');
    final c = res.cookies.firstWhere((c) => c.name == 'goomcafe_guest');
    return Guest._('${c.name}=${c.value}');
  }

  Future<void> post(String path, Object body, {required int want}) async {
    final req = await trusting().postUrl(Uri.parse('$server/api/v1$path'));
    req.headers.set('Cookie', cookie);
    req.headers.contentType = ContentType.json;
    req.write(jsonEncode(body));
    final res = await req.close();
    final text = await res.transform(utf8.decoder).join();
    expect(res.statusCode, want, reason: '$path: $text');
  }
}

Future<WaiterEvent> next(Stream<WaiterEvent> events, bool Function(WaiterEvent) test) =>
    events.firstWhere(test).timeout(const Duration(seconds: 10));

void main() {
  test('the waiter app serves table 2, on the test server', () async {
    expect(server, isNotEmpty, reason: 'run by deploy/test/e2e.sh --app');
    final run = jsonDecode(File(env['GOOMCAFE_E2E_JSON']!).readAsStringSync()) as Map<String, dynamic>;
    final t2 = run['table'] as String;
    final item = (run['items'] as Map).cast<String, String>();
    final api = HttpWaiterApi(server, client: IOClient(trusting()), retryAfter: const Duration(milliseconds: 200));

    // Signing in, and what the first screens read.
    final signIn = await api.login(run['waiter_code'] as String, run['waiter_pin'] as String, deviceId: 'e2e-app-${run['run']}');
    expect(signIn.waiter.name, 'Dawit E2E');
    expect(signIn.waiter.branch, run['branch']);
    final mine = await api.myTables();
    expect(mine.map((t) => t.id), contains(t2));
    final menu = await api.menu();
    final items = {for (final i in menu.expand((c) => c.items)) i.name: i};
    expect(items.keys, containsAll(['Macchiato', 'Tibs', 'Shiro']));
    print('signed in: ${signIn.waiter.name} at ${signIn.waiter.branch}; '
        'tables ${mine.map((t) => t.name).join(', ')}; menu ${items.keys.join(', ')}');

    // The open line: a guest at table 2 orders, and the app is told.
    final events = api.events().asBroadcastStream();
    final keep = events.listen((_) {});
    await Future<void>.delayed(const Duration(seconds: 1));
    final guest = await Guest.join(run['sticker'] as String);
    // Waited for before the order is sent: a broadcast stream does not keep
    // an event that comes before its listener.
    final ordered = next(events, (e) => e.kind == EventKind.newOrder && e.tableId == t2);
    await guest.post('/guest/orders', {
      'client_id': _uuid(),
      'items': [
        {'item_id': item['macchiato'], 'size_id': item['large'], 'quantity': 1},
        {'item_id': item['shiro'], 'quantity': 1},
      ],
    }, want: 201);
    final told = await ordered;
    print('the open line: ${told.kind} at ${told.tableName}');

    // Confirming it from the table's screen.
    var table = await api.table(t2);
    final waiting = table.waitingOrders.single;
    expect(waiting.lines.map((l) => l.name), ['Macchiato', 'Shiro']);
    await api.confirmOrder(t2, waiting.id);
    table = await api.table(t2);
    expect(table.waitingOrders, isEmpty);
    expect(table.summary.left, birr(35 + 180));
    print('confirmed: ${told.tableName} owes ${table.summary.left / 100} birr');

    // The bill, and paying: Telebirr, checked by the fake Goom Verify; the
    // same receipt again is refused; then cash, 5 birr over: up to 10 birr
    // over is the cafe's rounding, not a tip.
    final billPlease = next(events, (e) => e.kind == EventKind.billPlease && e.tableId == t2);
    await guest.post('/guest/calls', {'kind': 'bill'}, want: 200);
    await billPlease;
    final reference = 'FT${(run['run'] as String).toUpperCase()}APP-100';
    final checked = await api.checkPayment(t2, bank: 'Telebirr', reference: reference, readFrom: ReadFrom.typed, firstTry: DateTime.now());
    expect(checked.outcome, CheckOutcome.verified);
    expect(checked.left, birr(115));
    final again = await api.checkPayment(t2, bank: 'Telebirr', reference: reference, readFrom: ReadFrom.typed, firstTry: DateTime.now());
    expect(again.outcome, CheckOutcome.alreadyUsed);
    final cash = await api.payCash(t2, birr(120));
    expect(cash.closed, isTrue);
    expect(cash.payment!.tip, 0);
    expect(cash.payment!.rounding, birr(5));
    print('paid: Telebirr 100 birr verified, the same receipt again ${again.outcome}; 120 birr cash closes it, 5 birr rounding');

    // The waiter's day: table 1 from the first part, and table 2.
    final day = await api.myDay();
    expect(day.tablesSettled, 2);
    expect(day.tips, birr(30));
    expect(await api.myPayments(), hasLength(4));
    print('my day: ${day.tablesSettled} tables, ${day.tips / 100} birr tips, 4 payments');

    await keep.cancel();
    await api.logout();
  }, timeout: const Timeout(Duration(minutes: 2)));
}

String _uuid() {
  final rand = Random.secure();
  final r = List<int>.generate(16, (_) => rand.nextInt(256));
  r[6] = (r[6] & 0x0f) | 0x40;
  r[8] = (r[8] & 0x3f) | 0x80;
  final h = r.map((b) => b.toRadixString(16).padLeft(2, '0')).join();
  return '${h.substring(0, 8)}-${h.substring(8, 12)}-${h.substring(12, 16)}-${h.substring(16, 20)}-${h.substring(20)}';
}
