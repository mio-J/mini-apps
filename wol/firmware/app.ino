// 你自己的程序写在这个文件里，组网部分不用动。
//   appSetup()  开机跑一次
//   appLoop()   反复跑。它在单独的任务里，写得慢或者用 delay() 都不影响组网
//   appWeb()    添加网页接口（只有组网里的设备能打开）
//
// 现在的功能：ESP32 Remote，网页 http://板子的组网IP/remote（旧地址 /pc 也能用）
//   远程开机：定时扫描板子所在的局域网，见过的设备会记住（断电不丢），关机后也留在列表里，点“开机”就发网络唤醒包。
//   按网络分开记：只显示板子现在所在网络的设备，换网络后马上重扫。网页上点刷新就重扫一遍。
//   电脑要插网线，并在 BIOS 里打开网络唤醒。
// 加新功能：这里加接口，网页 esp32-pc.html 的 MODULES 里加一项。
//
// 也可以让板子代替手按开机键。主板 PWR_SW 的两根针是“地”和“感知口”，把感知口接地半秒就是按一下。两种接法：
//   直接接：板子 GND 接地针，引脚接感知针，BTN_ON 设 LOW。先用万用表量感知针的电压，约 3.3V 才能直接接，
//           5V 会烧板子，要加三极管。板子断电时可能让电脑误以为一直按着开机键，所以板子要单独供电。
//   继电器：信号脚接引脚，输出端两根线和 PWR_SW 两根针并联。高电平触发的模块 BTN_ON 设 HIGH。
#define BTN_PIN -1       // -1 = 不用。要用就改成引脚号，比如 26，然后 POST /pc/press（同样要带 X-PC: 1）
#define BTN_ON  LOW      // LOW 时用开漏模式：只拉低或松开，绝不往主板送电
#define BTN_MS  500      // 按住多久。不要超过 1 秒，按 4 秒以上会强制关机
#include <Preferences.h>
#include <NetworkUdp.h>
#include "esp_netif.h"
#include "esp_netif_net_stack.h"
#include "lwip/etharp.h"
#include "netif/ethernet.h"
#include "lwip/tcpip.h"
#include "esp_rom_crc.h"
#include "esp32_pc_page.h"  // 网页（gzip），由 esp32-pc.html 生成

#define DEV_MAX    80
#define SCAN_EVERY 1800000  // 没人看网页时，每 30 分钟扫一次
#define SCAN_GAP   2000    // 两次扫描至少隔这么久（防止连点）
#define NET_MAX    8       // 最多记住几个网络，再多就忘掉最久没去过的那个（连同它的设备）
enum { D_PC = 1, D_NAMED = 2, D_TYPED = 4 };  // 是电脑 / 名字是人起的 / 类型是人选的
// net：属于 nets 里的第几个网络（从 1 数），0 = 不知道（升级前存的）。占的是原来的保留字节，闪存里的旧数据照样能读
struct Dev { uint8_t mac[6], flags, net; uint32_t ip; char name[24]; };  // 存进闪存
struct Live { uint32_t seen; bool on; uint8_t tries; };                  // 只在内存里；seen = 开机后第几秒见到，0 = 还没见过
// 区分网络靠路由器的网卡地址：WiFi 名字可能重名，网段（192.168.1.x）更是到处一样
struct Net { uint32_t id, used; };  // id = 路由器网卡地址的校验值，0 = 空位；used 越大越近去过
static Dev devs[DEV_MAX];
static Live live[DEV_MAX];
static Net nets[NET_MAX];
static int devN;
static bool devDirty;
static SemaphoreHandle_t devLock;  // devs/live/devN/nets：扫描任务写，网页任务读写
static volatile bool scanWant = true, scanning;
static volatile uint32_t scanEnd;
static volatile int curNet = -1;   // 现在在 nets 里的第几个（从 0 数）；-1 = 刚开机或刚换网络，还没扫出来
struct DevGuard { DevGuard() { xSemaphoreTake(devLock, portMAX_DELAY); } ~DevGuard() { xSemaphoreGive(devLock); } };

static uint32_t upSec() { return millis() / 1000 + 1; }
static void devSave() {
  if (!devDirty) return;
  Dev *copy = (Dev *)malloc(sizeof devs);
  if (!copy) return;  // 下次再存
  Net nc[NET_MAX];
  int n;
  { DevGuard g; devDirty = false; n = devN; memcpy(copy, devs, sizeof devs); memcpy(nc, nets, sizeof nets); }
  Preferences p;
  p.begin("lan", false);
  if (n) p.putBytes("v1", copy, sizeof(Dev) * n); else p.remove("v1");
  p.putBytes("nets", nc, sizeof nc);
  p.end();
  free(copy);
}
static int devFind(const uint8_t *mac) { for (int i = 0; i < devN; i++) if (!memcmp(devs[i].mac, mac, 6)) return i; return -1; }
static void devDrop(int i) {
  for (; i < devN - 1; i++) { devs[i] = devs[i + 1]; live[i] = live[i + 1]; }
  devN--;
  devDirty = true;
}
// 进入网络 id，返回它在 nets 里的位置。新网络放进空位，没空位就顶掉最久没去过的，那个网络的设备一起忘掉
static int netUse(uint32_t id) {
  DevGuard g;
  int k = -1;
  uint32_t top = 0;
  for (int i = 0; i < NET_MAX; i++) {
    if (nets[i].used > top) top = nets[i].used;
    if (nets[i].id == id) k = i;
  }
  if (k < 0) {
    for (int i = 0; i < NET_MAX; i++) if (k < 0 || nets[i].used < nets[k].used) k = i;  // 空位的 used 是 0，会先被选中
    if (nets[k].id) for (int i = devN - 1; i >= 0; i--) if (devs[i].net == k + 1) devDrop(i);
    nets[k] = {id, 0};
    devDirty = true;
  }
  if (!nets[k].used || nets[k].used != top) { nets[k].used = top + 1; devDirty = true; }  // 已经是最近的就不动，省得每次都写闪存
  return k;
}
static void devSeen(uint32_t ip, const uint8_t *mac, int net) {
  DevGuard g;
  int i = devFind(mac);
  if (i < 0) {
    if (devN == DEV_MAX) {  // 满了：挤掉最久没见的，但不动电脑和起过名字的
      int old = -1;
      for (int k = 0; k < devN; k++) if (!live[k].on && !devs[k].flags && (old < 0 || live[k].seen < live[old].seen)) old = k;
      if (old < 0) return;
      devDrop(old);
    }
    i = devN++;
    devs[i] = {};
    live[i] = {};
    memcpy(devs[i].mac, mac, 6);
    devDirty = true;
  }
  if (devs[i].ip != ip) { devs[i].ip = ip; devDirty = true; }
  if (devs[i].net != net + 1) { devs[i].net = net + 1; devDirty = true; }  // 笔记本换了网络：跟着搬过来
  live[i].seen = upSec();
}

// 局域网扫描：逐个地址发 ARP 询问，慢慢发，一轮约 8 秒。ARP 是设备联网必须应答的，防火墙拦不住。
// 询问时来源地址填 0.0.0.0（标准的“地址探测”），这样回复不会进系统的 ARP 表。那张表只有 10 格，
// 被扫描塞满会挤掉正在通信的设备，网页就会卡几秒。回复由 arpSniff 截下来。
struct ArpHit { uint32_t ip; uint8_t mac[6]; };
static ArpHit hits[48];
static volatile int hitN;
static portMUX_TYPE hitMux = portMUX_INITIALIZER_UNLOCKED;
static netif_input_fn wifiInput;
static err_t arpSniff(struct pbuf *p, struct netif *n) {  // 在 WiFi 任务里运行，只抄一份，原包照常交给系统
  const uint8_t *b = (const uint8_t *)p->payload;
  if (scanning && p->len >= 42 && b[12] == 8 && b[13] == 6 && b[20] == 0 && b[21] == 2) {
    portENTER_CRITICAL(&hitMux);
    if (hitN < 48) { ArpHit &h = hits[hitN++]; memcpy(h.mac, b + 22, 6); h.ip = (uint32_t)b[28] << 24 | b[29] << 16 | b[30] << 8 | b[31]; }
    portEXIT_CRITICAL(&hitMux);
  }
  return wifiInput(p, n);
}
static void arpAsk(struct netif *n, uint32_t ip) {
  static const struct eth_addr all = {{0xff, 0xff, 0xff, 0xff, 0xff, 0xff}};
  LOCK_TCPIP_CORE();
  struct pbuf *p = pbuf_alloc(PBUF_LINK, 28, PBUF_RAM);
  if (p) {
    uint8_t *b = (uint8_t *)p->payload;
    memcpy(b, "\0\1\x08\0\6\4\0\1", 8);
    memcpy(b + 8, n->hwaddr, 6);
    memset(b + 14, 0, 10);
    b[24] = ip >> 24; b[25] = ip >> 16; b[26] = ip >> 8; b[27] = ip;
    ethernet_output(n, p, (struct eth_addr *)n->hwaddr, &all, ETHTYPE_ARP);
    pbuf_free(p);
  }
  UNLOCK_TCPIP_CORE();
}
static void arpCollect(uint32_t base, uint8_t *got, int net) {
  for (;;) {
    ArpHit h;
    portENTER_CRITICAL(&hitMux);
    bool any = hitN > 0;
    if (any) h = hits[--hitN];
    portEXIT_CRITICAL(&hitMux);
    if (!any) return;
    if ((h.ip & ~255u) != base) continue;
    got[(h.ip & 255) / 8] |= 1 << (h.ip & 7);
    devSeen(h.ip, h.mac, net);
  }
}
// 认出现在是哪个网络：问路由器的网卡地址，取校验值。路由器不答就用 WiFi 名 + 路由器地址凑一个
static uint32_t netId(struct netif *n, uint32_t gw) {
  for (int r = 0; r < 3 && gw; r++) {
    arpAsk(n, gw);
    for (uint32_t t0 = millis(); millis() - t0 < 300; delay(20)) {
      ArpHit h;
      bool hit = false;
      portENTER_CRITICAL(&hitMux);
      for (int i = 0; i < hitN; i++) if (hits[i].ip == gw) { h = hits[i]; hit = true; break; }
      portEXIT_CRITICAL(&hitMux);
      if (hit) { uint32_t id = esp_rom_crc32_le(0, h.mac, 6); return id ? id : 1; }  // 0 表示空位，不能用
    }
  }
  String s = WiFi.SSID();
  uint32_t id = esp_rom_crc32_le(gw, (const uint8_t *)s.c_str(), s.length()) ^ 0x5a5a5a5a;
  return id ? id : 1;
}
static void setName(uint32_t ip, const char *s, int len, bool pc, bool better) {
  char b[24];
  int n = 0;
  for (int i = 0; i < len; i++) { uint8_t c = s[i]; if (c < 32 || c == '"' || c == '\\' || c == 127) return; }
  while (len && s[len - 1] == ' ') len--;
  while (n < len && n < (int)sizeof b - 1) { b[n] = s[n]; n++; }
  if (n < len) while (n && ((uint8_t)s[n] & 0xc0) == 0x80) n--;  // 不截断半个汉字
  b[n] = 0;
  DevGuard g;
  for (int i = 0; i < devN; i++) if (devs[i].ip == ip && live[i].on) {
    Dev &d = devs[i];
    // 答了 NetBIOS 的是 Windows 电脑；答了 mDNS 且网卡地址不是随机的，多半也是电脑（手机用随机地址，BRW/BRN 是兄弟打印机）
    if ((pc || !(d.mac[0] & 2)) && memcmp(b, "BRW", 3) && memcmp(b, "BRN", 3) && !(d.flags & (D_TYPED | D_PC))) { d.flags |= D_PC; devDirty = true; }
    if (n && !(d.flags & D_NAMED) && (better || !d.name[0]) && strcmp(d.name, b)) { strcpy(d.name, b); devDirty = true; }
  }
}
#define NAME_BUF 600
static void nameReplies(NetworkUDP &u, uint8_t *b, uint32_t ms) {
  for (uint32_t t0 = millis(); millis() - t0 < ms;) {
    if (u.parsePacket() <= 0) { delay(10); continue; }
    uint32_t ip = ntohl((uint32_t)u.remoteIP());
    int port = u.remotePort(), len = u.read(b, NAME_BUF);
    u.clear();
    if (len < 12 || !(b[2] & 0x80)) continue;
    if (port == 137) {
      if (len < 57) continue;
      for (int k = 0, at = 57; k < b[56] && at + 18 <= len; k++, at += 18)
        if (b[at + 15] == 0 && !(b[at + 16] & 0x80)) { setName(ip, (char *)b + at, 15, true, false); break; }
    } else if (port == 5353) {
      int at = 12, qd = b[4] << 8 | b[5], an = b[6] << 8 | b[7];
      auto skip = [&]() { while (at < len && b[at] && b[at] < 0xc0) at += b[at] + 1; at += at < len && b[at] ? 2 : 1; };
      while (qd-- > 0 && at < len) { skip(); at += 4; }
      while (an-- > 0 && at < len) {
        skip();
        if (at + 10 > len) break;
        int type = b[at] << 8 | b[at + 1], rd = b[at + 8] << 8 | b[at + 9];
        at += 10;
        if (type == 12 && at < len && b[at] < 64 && at + 1 + b[at] <= len) { setName(ip, (char *)b + at + 1, b[at], false, true); break; }
        at += rd;
      }
    }
  }
}
// 问名字：NetBIOS（Windows 电脑会答，顺便认出是电脑）和 mDNS（苹果、打印机、新版 Windows 会答）
static void askNames() {
  static uint8_t b[NAME_BUF];
  uint32_t ips[DEV_MAX];
  int n = 0;
  { DevGuard g; for (int i = 0; i < devN; i++) if (live[i].on && live[i].tries < 2 && !(devs[i].flags & D_NAMED) && (!devs[i].name[0] || !(devs[i].flags & D_PC))) { live[i].tries++; ips[n++] = devs[i].ip; } }
  if (!n) return;
  NetworkUDP u;
  if (!u.begin(47322)) return;
  for (int i = 0; i < n; i++) {
    static const uint8_t nb[] = {0x6d, 0x6e, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 32, 'C', 'K'};
    memset(b, 'A', 45); memcpy(b, nb, sizeof nb);
    memcpy(b + 45, "\0\0\x21\0\1", 5);
    if (u.beginPacket(IPAddress(htonl(ips[i])), 137)) { u.write(b, 50); u.endPacket(); }
    uint8_t *q = b;
    memcpy(q, "\x6d\x6e\0\0\0\1\0\0\0\0\0\0", 12); q += 12;
    for (int k = 0; k < 4; k++) { q[0] = sprintf((char *)q + 1, "%u", (unsigned)(ips[i] >> (8 * k) & 255)); q += q[0] + 1; }
    memcpy(q, "\7in-addr\4arpa\0\0\x0c\0\1", 18); q += 18;
    if (u.beginPacket(IPAddress(htonl(ips[i])), 5353)) { u.write(b, q - b); u.endPacket(); }
    nameReplies(u, b, 25);  // 边问边收，不然回复太多会丢
  }
  nameReplies(u, b, 1500);
  u.stop();
}
static void lanScan() {
  esp_netif_t *sta = esp_netif_get_handle_from_ifkey("WIFI_STA_DEF");
  struct netif *n = sta ? (struct netif *)esp_netif_get_netif_impl(sta) : NULL;
  uint32_t me = ntohl((uint32_t)WiFi.localIP()), base = me & ~255u;
  if (!n || !me) return;
  scanning = true;
  uint32_t t0 = upSec();
  uint8_t got[32] = {};
  // 只在扫描期间截包，每次重新挂上：重启无线后系统会把 input 还原
  LOCK_TCPIP_CORE();
  if (n->input != arpSniff) { wifiInput = n->input; n->input = arpSniff; }
  UNLOCK_TCPIP_CORE();
  int net = netUse(netId(n, ntohl((uint32_t)WiFi.gatewayIP())));
  { // 升级前存的设备不知道属于哪个网络（net = 0）：按网段认领，和现在同一个网段的归这个网络，别的等板子到了那个网段再认领。
    // 记在这个网络、网段却对不上的（之前归错了），放回“不知道”。同一个路由器下网段不会变，被扫到的设备地址总是对得上
    DevGuard g;
    for (int i = 0; i < devN; i++) {
      bool same = (devs[i].ip & ~255u) == base;
      if (!devs[i].net && same) { devs[i].net = net + 1; devDirty = true; }
      else if (devs[i].net == net + 1 && !same) { devs[i].net = 0; devDirty = true; }
    }
  }
  curNet = net;  // 从这里起网页就显示这个网络的设备（上次来时见过的先显示离线，扫到了再变在线）
  for (int pass = 0; pass < 2; pass++) {
    for (int h = 1, k = 0; h < 255; h++) {
      if (base + h != me && !(got[h / 8] >> (h & 7) & 1)) { arpAsk(n, base + h); k++; }
      if (k == 8 || h == 254) { delay(120); arpCollect(base, got, net); k = 0; }
    }
  }
  for (int r = 0; r < 3; r++) {  // 手机省电时应答慢：上次在线、这次没答的再单独问几遍
    uint32_t ips[DEV_MAX];
    int k = 0;
    { DevGuard g; for (int i = 0; i < devN; i++) if (live[i].on && live[i].seen < t0 && devs[i].net == net + 1 && (devs[i].ip & ~255u) == base) ips[k++] = devs[i].ip; }
    if (!k) break;
    while (k--) { arpAsk(n, ips[k]); delay(30); }
    delay(300);
    arpCollect(base, got, net);
  }
  LOCK_TCPIP_CORE();
  if (n->input == arpSniff) n->input = wifiInput;
  UNLOCK_TCPIP_CORE();
  if (WiFi.status() != WL_CONNECTED) { scanWant = true; scanEnd = millis(); scanning = false; return; }  // 扫到一半断网：不算数，重来
  { DevGuard g; for (int i = 0; i < devN; i++) live[i].on = live[i].seen >= t0; }
  askNames();
  devSave();
  Serial.printf("[LAN] %d 台设备，任务栈剩余 %u\n", devN, (unsigned)uxTaskGetStackHighWaterMark(NULL));
  scanEnd = millis();
  scanning = false;
}

static bool parseMac(const String &s, uint8_t *mac) {
  int n = 0;
  for (char c : s) {
    if (c == ':' || c == '-' || c == ' ') continue;
    int v = c >= '0' && c <= '9' ? c - '0' : (c | 32) >= 'a' && (c | 32) <= 'f' ? (c | 32) - 'a' + 10 : -1;
    if (v < 0 || n >= 12) return false;
    mac[n / 2] = n & 1 ? mac[n / 2] | v : v << 4;
    n++;
  }
  return n == 12;
}
static bool wake(const uint8_t *mac) {
  uint8_t pkt[102];
  memset(pkt, 0xff, 6);
  for (int i = 1; i <= 16; i++) memcpy(pkt + i * 6, mac, 6);
  NetworkUDP u;
  int ok = 0;
  for (int i = 0; i < 3; i++) {  // 发 3 次，防止丢包
    ok += u.beginPacket(WiFi.broadcastIP(), 9) && u.write(pkt, sizeof pkt) == sizeof pkt && u.endPacket();
    delay(50);
  }
  u.stop();
  return ok > 0;
}

void appSetup() {
  if (BTN_PIN >= 0) { digitalWrite(BTN_PIN, !BTN_ON); pinMode(BTN_PIN, BTN_ON == LOW ? OUTPUT_OPEN_DRAIN : OUTPUT); digitalWrite(BTN_PIN, !BTN_ON); }
  DevGuard g;
  Preferences p;
  if (p.begin("lan", true)) {
    devN = p.getBytes("v1", devs, sizeof devs) / sizeof(Dev);
    if (p.getBytesLength("nets") == sizeof nets) p.getBytes("nets", nets, sizeof nets);
    p.end();
  }
}
// 换了网络（WiFi 名、路由器地址或网段变了）：先不显示任何设备，马上重扫，扫出是哪个网络再显示那个网络的
static void netCheck() {
  static uint32_t last;
  String s = WiFi.SSID();
  uint32_t k = esp_rom_crc32_le(ntohl((uint32_t)WiFi.gatewayIP()) ^ (ntohl((uint32_t)WiFi.localIP()) & ~255u), (const uint8_t *)s.c_str(), s.length());
  if (k == last) return;
  last = k;
  curNet = -1;
  { DevGuard g; for (int i = 0; i < devN; i++) live[i].on = false; }
  scanEnd = 0;  // 不用等扫描间隔
  scanWant = true;
}
void appLoop() {
  delay(200);
  static bool first = true;
  if (first && mnetOnline()) { first = false; delay(5000); }  // 先让组网连好，再开始扫描
  if (first || WiFi.status() != WL_CONNECTED) return;
  netCheck();
  uint32_t ago = millis() - scanEnd;
  if (scanWant ? !scanEnd || ago > SCAN_GAP : ago > SCAN_EVERY) { scanWant = false; lanScan(); }
  devSave();  // 网页上改了名字、删了设备
}

// 操作类请求必须带 X-PC 头：别的网站的网页没法偷偷触发开机
#define TXT "text/plain; charset=utf-8"
static bool pcAllowed(WebServer &web) {
  if (viaMesh() && web.header("X-PC") == "1") return true;
  web.send(403, TXT, "不允许");
  return false;
}
static String jsonStr(const String &s) {
  String o = "\"";
  for (char c : s) { if (c == '"' || c == '\\') o += '\\'; if ((uint8_t)c >= 32) o += c; }
  return o + "\"";
}
static String macStr(const uint8_t *a) { char m[18]; snprintf(m, sizeof m, "%02X:%02X:%02X:%02X:%02X:%02X", a[0], a[1], a[2], a[3], a[4], a[5]); return m; }
static bool macArg(WebServer &web, uint8_t *mac) {
  if (parseMac(web.arg("mac"), mac)) return true;
  web.send(400, TXT, "网卡地址格式不对");
  return false;
}
void appWeb(WebServer &web) {
  static const char *hdr[] = {"X-PC", "If-None-Match"};
  web.collectHeaders(hdr, 2);
  web.on("/lan", HTTP_GET, [&web]() {
    if (!viaMesh()) { web.send(403); return; }
    if (web.hasArg("scan") && web.header("X-PC") == "1" && !scanning) scanWant = true;  // 顺便开始扫描，省一次来回；正在扫就不再排一轮
    uint32_t gw = ntohl((uint32_t)WiFi.gatewayIP()), now = upSec();
    int net = curNet, out = 0;  // 只列现在这个网络的设备；还没认出网络时一台也不列
    String j;
    j.reserve(1500);
    web.setContentLength(CONTENT_LENGTH_UNKNOWN);  // 设备多，分段发送，不占一大块内存
    web.send(200, "application/json", "");
    j = "{\"scanning\":" + String(scanning || scanWant ? 1 : 0) + ",\"ago\":" + String(scanEnd && net >= 0 ? (int)((millis() - scanEnd) / 1000) : -1) + ",\"ssid\":" + jsonStr(WiFi.SSID()) + ",\"devs\":[";
    for (int i = 0; net >= 0; i++) {
      Dev d; Live l;
      { DevGuard g; if (i >= devN) break; d = devs[i]; l = live[i]; }
      if (d.net != net + 1) continue;
      j += String(out++ ? "," : "") + "{\"mac\":\"" + macStr(d.mac) + "\",\"ip\":\"" + ipStr(d.ip) + "\",\"name\":" + jsonStr(d.name) +
           ",\"pc\":" + String(d.flags & D_PC ? 1 : 0) + ",\"on\":" + String(l.on ? 1 : 0) + ",\"gw\":" + String(d.ip == gw && l.on ? 1 : 0) +
           ",\"ago\":" + String(l.seen ? (int)(now - l.seen) : -1) + "}";
      if (j.length() > 1200) { web.sendContent(j); j = ""; }
    }
    web.sendContent(j + "]}");
    web.sendContent("");
  });
  web.on("/lan/scan", HTTP_POST, [&web]() { if (pcAllowed(web)) { if (!scanning) scanWant = true; web.send(200, TXT, scanning ? "正在扫描" : "开始扫描"); } });
  web.on("/lan/wake", HTTP_POST, [&web]() {
    uint8_t mac[6];
    if (!pcAllowed(web) || !macArg(web, mac)) return;
    bool ok = wake(mac);
    web.send(ok ? 200 : 500, TXT, ok ? "开机信号已发出" : "发送失败");
  });
  web.on("/lan/set", HTTP_POST, [&web]() {  // name：改名，留空 = 恢复自动识别；pc：1 = 电脑，0 = 不是
    uint8_t mac[6];
    if (!pcAllowed(web) || !macArg(web, mac)) return;
    String n = web.arg("name");
    n.trim();
    bool ok = n.length() < sizeof devs[0].name;
    for (char c : n) if (c == '"' || c == '\\' || (uint8_t)c < 32) ok = false;
    if (!ok) { web.send(400, TXT, "名称最多 7 个汉字或 23 个字母"); return; }
    {
      DevGuard g;
      int i = devFind(mac);
      if (i < 0) { web.send(404, TXT, "没有这台设备"); return; }
      Dev &d = devs[i];
      if (web.hasArg("name")) {
        strcpy(d.name, n.c_str());
        if (n.length()) d.flags |= D_NAMED; else { d.flags &= ~D_NAMED; live[i].tries = 0; }
      }
      if (web.hasArg("pc")) d.flags = (d.flags & ~D_PC) | D_TYPED | (web.arg("pc") == "1" ? D_PC : 0);
      devDirty = true;
    }
    web.send(200, TXT, "已保存");
  });
  web.on("/lan/del", HTTP_POST, [&web]() {
    uint8_t mac[6];
    if (!pcAllowed(web) || !macArg(web, mac)) return;
    { DevGuard g; int i = devFind(mac); if (i < 0) { web.send(404, TXT, "没有这台设备"); return; } devDrop(i); }
    web.send(200, TXT, "已删除");
  });
  web.on("/status", HTTP_GET, [&web]() {
    if (!viaMesh()) { web.send(403); return; }
    mnet_status_t st;
    mnet_get_status(&st);
    web.send(200, "application/json", "{\"up\":" + String(millis() / 1000) + ",\"heap\":" + String(freeRam() / 1024) + ",\"ssid\":" + jsonStr(WiFi.SSID()) +
      ",\"rssi\":" + String((int)WiFi.RSSI()) + ",\"ip\":\"" + WiFi.localIP().toString() + "\",\"mesh\":\"" + ipStr(st.ip) + "\",\"relay\":" + String(st.home_derp) +
      ",\"reset\":" + jsonStr(resetWhy()) + "}");
  });
  web.on("/pc/press", HTTP_POST, [&web]() {
    if (!pcAllowed(web)) return;
    if (BTN_PIN < 0) { web.send(404); return; }
    digitalWrite(BTN_PIN, BTN_ON);
    delay(BTN_MS);
    digitalWrite(BTN_PIN, !BTN_ON);
    web.send(200, TXT, "已按一下开机键");
  });
  auto pageFn = [&web]() {
    if (!viaMesh()) { web.send(403); return; }
    static const String tag = "\"" + String(esp_rom_crc32_le(0, PC_PAGE_GZ, PC_PAGE_GZ_LEN), HEX) + "\"";
    web.sendHeader("Cache-Control", "no-cache");
    web.sendHeader("ETag", tag);
    if (web.header("If-None-Match") == tag) { web.send(304); return; }  // 手机里存的网页还是最新的，不用重发
    web.sendHeader("Content-Encoding", "gzip");
    web.send_P(200, "text/html; charset=utf-8", (const char *)PC_PAGE_GZ, PC_PAGE_GZ_LEN);  // 直接从闪存发送
  };
  web.on("/remote", HTTP_GET, pageFn);
  web.on("/pc", HTTP_GET, pageFn);
  web.on("/favicon.ico", [&web]() { web.send(204); });
}

// 放在核心 1：核心 0 要留给 WiFi，那边长时间占满 CPU 会触发看门狗重启
static void appTask(void *) { appSetup(); for (;;) appLoop(); }
void appStart() { devLock = xSemaphoreCreateMutex(); xTaskCreatePinnedToCore(appTask, "app", 4096, NULL, 1, NULL, 1); }
