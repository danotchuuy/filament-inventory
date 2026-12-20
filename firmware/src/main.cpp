// Filament station firmware.
//
// Put a spool on the platform: the PN532 reads its tag, the load cell weighs
// it, both go to the inventory server, and the display shows where the spool
// belongs. The server also picks the state the roll is probably in (wrapped,
// bagged, bare...); turn the knob to choose another and press to confirm.
//
// With nothing on the platform, turning the knob picks the mode: normal use
// (rolls going back on the rack), receiving a shipment (new rolls) to the
// right, and taking rolls out to the printer to the left. A roll that weighs
// in empty can be archived with a press of the knob.
// All inventory logic lives on the server.
#include <Arduino.h>
#include <Adafruit_GFX.h>
#include <Adafruit_PN532.h>
#include <Adafruit_ST7789.h>
#include <ArduinoJson.h>
#include <HTTPClient.h>
#include <HX711.h>
#include <Preferences.h>
#include <SPI.h>
#include <WiFi.h>
#include <Wire.h>
#include <mbedtls/md.h>

#include "config.h"

// 1: the display's header is on the left as you read it; 3: on the right.
// The RGB light on the dev board: GPIO 48 on most, 38 on the v1.1 board.
#ifndef STATUS_LED_PIN
#define STATUS_LED_PIN 48
#endif
#ifndef TFT_ROTATION
#define TFT_ROTATION 3
#endif

// Sectors 0-4 hold every field the server reads.
static const uint8_t SECTORS_TO_READ = 5;
static const uint8_t BLOCKS_TO_READ = SECTORS_TO_READ * 4;

Adafruit_PN532 nfc(PIN_PN532_IRQ, PIN_PN532_RST);
Adafruit_ST7789 tft(&SPI, PIN_TFT_CS, PIN_TFT_DC, PIN_TFT_RST);
HX711 scale;
Preferences prefs;

static bool nfcOk = false;
static float calFactor = 420.0f; // raw counts per gram; replaced by calibration
static bool idleDirty = true;      // the idle screen needs a full redraw
static bool showingResult = false; // a scan result is on screen
static uint32_t resultAt = 0;

// What the last scan returned, kept so the knob can change the roll's state.
static const uint8_t MAX_STATES = 12;
static struct {
  long id;
  char name[41];
} states[MAX_STATES];
static uint8_t stateCount = 0;
static long currentState = -1;
static bool lastScanOk = false;
static float lastGrams = 0;
static String lastPayload;

// Receive-shipment mode: scans are of rolls arriving, not coming back from
// the printer. It switches itself off after a while so that it is not left
// on by mistake.
static const int8_t MODE_CHECKOUT = -1, MODE_NORMAL = 0, MODE_RECEIVE = 1;
static int8_t mode = MODE_NORMAL;
static bool emptyOffered = false; // the last result was an empty roll: a press archives it
static uint32_t modeTouched = 0;

// Start-up reports go to both of the board's USB ports: its own (Serial) and
// the one behind the serial chip (Serial0).
static void logf(const char *fmt, ...) {
  char line[160];
  va_list ap;
  va_start(ap, fmt);
  vsnprintf(line, sizeof(line), fmt, ap);
  va_end(ap);
  Serial.print(line);
#if ARDUINO_USB_CDC_ON_BOOT
  Serial0.print(line);
#endif
}

// The board's own RGB light: blue while busy, green for a good scan, amber
// or red for trouble, and a dim colour for the mode while idle.
static void led(uint8_t r, uint8_t g, uint8_t b) {
#if STATUS_LED_PIN >= 0
  static uint32_t shown = 0xff000000;
  uint32_t want = ((uint32_t)r << 16) | ((uint32_t)g << 8) | b;
  if (want == shown) return;
  shown = want;
  rgbLedWrite(STATUS_LED_PIN, r, g, b);
#endif
}

static void beep(uint16_t hz, uint16_t ms) {
#if PIN_BUZZER >= 0
  tone(PIN_BUZZER, hz, ms);
#endif
}
static const uint32_t RECEIVE_TIMEOUT_MS = 15UL * 60UL * 1000UL;

// One count per detent: on a falling edge of A, B tells the direction.
static volatile int32_t encCount = 0;
static void IRAM_ATTR onEncoder() {
  static uint32_t lastUs = 0;
  uint32_t t = micros();
  if (t - lastUs < 1500) return; // contact bounce
  lastUs = t;
  encCount += digitalRead(PIN_ENC_B) ? 1 : -1;
}
static int32_t encoderDelta() {
  noInterrupts();
  int32_t d = encCount;
  encCount = 0;
  interrupts();
  return d;
}

// ---------- display ----------

static const uint16_t BG = ST77XX_BLACK, FG = ST77XX_WHITE, DIM = 0x8410;

static void header(const char *title, uint16_t color) {
  tft.fillScreen(BG);
  tft.fillRect(0, 0, tft.width(), 30, color);
  tft.setTextColor(ST77XX_BLACK);
  tft.setTextSize(2);
  tft.setCursor(8, 7);
  tft.print(title);
}

static void message(const char *title, uint16_t color, const String &l1, const String &l2 = "") {
  header(title, color);
  if (color == ST77XX_RED) led(40, 0, 0);
  else if (color == ST77XX_ORANGE) led(40, 14, 0);
  else if (color == ST77XX_GREEN) led(0, 40, 0);
  else led(0, 0, 40);
  tft.setTextColor(FG);
  tft.setTextSize(2);
  tft.setTextWrap(true);
  tft.setCursor(8, 50);
  tft.print(l1);
  tft.setCursor(8, 120);
  tft.setTextColor(DIM);
  tft.print(l2);
  showingResult = false;
  idleDirty = true;
}

// The scale's reading, kept current in a corner of a scan result.
static long liveShown = LONG_MIN;
static void drawLiveWeight(float grams) {
  long g = lroundf(grams);
  if (g == liveShown) return;
  liveShown = g;
  tft.fillRect(232, 62, 88, 34, BG);
  tft.setTextColor(DIM);
  tft.setTextSize(1);
  tft.setCursor(232, 64);
  tft.print("ON THE SCALE");
  tft.setTextColor(FG);
  tft.setTextSize(2);
  tft.setCursor(232, 78);
  tft.printf("%ld g", g);
}

static void drawIdle(float grams) {
  // A result stays up for a minute after the spool is lifted, so it can be
  // read on the way to the rack.
  if (showingResult && millis() - resultAt < 60000) {
    drawLiveWeight(grams);
    return;
  }
  showingResult = false;
  if (WiFi.status() != WL_CONNECTED) led(10, 0, 0);
  else if (mode == MODE_RECEIVE) led(8, 0, 10);
  else if (mode == MODE_CHECKOUT) led(10, 7, 0);
  else led(0, 5, 0);
  if (idleDirty) {
    if (mode == MODE_RECEIVE) {
      header("Receiving shipment", ST77XX_ORANGE);
    } else if (mode == MODE_CHECKOUT) {
      header("Taking out", ST77XX_MAGENTA);
    } else {
      header("Ready", ST77XX_GREEN);
    }
    tft.setTextColor(DIM);
    tft.setTextSize(1);
    tft.setCursor(8, 180);
    tft.print(mode == MODE_NORMAL ? "Knob right: receive a shipment. Left: take rolls out."
                                  : "Turn the knob back for normal use.");
    tft.setTextColor(DIM);
    tft.setTextSize(2);
    tft.setCursor(8, 50);
    tft.print("Place a spool on");
    tft.setCursor(8, 74);
    tft.print("the platform");
    tft.setCursor(8, 200);
    tft.print(WiFi.status() == WL_CONNECTED ? "WiFi OK" : "WiFi down");
    idleDirty = false;
  }
  tft.fillRect(8, 120, 300, 40, BG);
  tft.setTextColor(FG);
  tft.setTextSize(4);
  tft.setCursor(8, 124);
  tft.printf("%d g", (int)lroundf(grams));
}

static uint16_t parseColor(const char *hex) {
  if (strlen(hex) < 6) return DIM;
  char buf[7];
  memcpy(buf, hex, 6);
  buf[6] = 0;
  uint32_t v = strtoul(buf, nullptr, 16);
  return tft.color565(v >> 16, (v >> 8) & 0xff, v & 0xff);
}

static void drawResult(JsonDocument &doc) {
  led(0, 40, 0);
  JsonObject sp = doc["spool"];
  JsonObject loc = sp["loc"];
  bool placed = !loc.isNull();

  // Remember the states on offer and which one the server applied.
  stateCount = 0;
  for (JsonObject st : doc["states"].as<JsonArray>()) {
    if (stateCount == MAX_STATES) break;
    states[stateCount].id = st["id"] | -1L;
    strlcpy(states[stateCount].name, st["name"] | "", sizeof(states[0].name));
    stateCount++;
  }
  currentState = sp["state_id"] | -1L;

  tft.fillScreen(BG);
  tft.fillRoundRect(8, 8, 44, 44, 6, parseColor(sp["color_hex"] | ""));
  tft.drawRoundRect(8, 8, 44, 44, 6, DIM);
  tft.setTextWrap(false);
  tft.setTextColor(FG);
  tft.setTextSize(2);
  tft.setCursor(62, 10);
  tft.print((const char *)(sp["detail"] | "?"));
  tft.setTextColor(DIM);
  tft.setCursor(62, 34);
  tft.printf("%s  %s", (const char *)(sp["color_name"] | ""), (const char *)(sp["form"] | ""));

  tft.setTextColor(FG);
  tft.setTextSize(3);
  tft.setCursor(8, 66);
  if (sp["remaining_g"].isNull()) {
    tft.print("not weighed");
  } else {
    tft.printf("%d g", sp["remaining_g"].as<int>());
    if (!sp["percent"].isNull()) tft.printf("  %d%%", sp["percent"].as<int>());
  }

  tft.drawFastHLine(8, 100, tft.width() - 16, DIM);
  emptyOffered = doc["empty"] | false;
  if (doc["archived"] | false) {
    tft.setTextColor(ST77XX_ORANGE);
    tft.setTextSize(3);
    tft.setCursor(8, 112);
    tft.print("ARCHIVED");
    tft.setTextSize(2);
    tft.setCursor(8, 150);
    tft.printf("Empty spools: %d", doc["empty_spools"] | 0);
  } else if (sp["in_printer"] | false) {
    tft.setTextColor(ST77XX_MAGENTA);
    tft.setTextSize(3);
    tft.setCursor(8, 112);
    tft.print("TO THE PRINTER");
    tft.setTextSize(2);
    tft.setCursor(8, 150);
    tft.print("Its rack slot is free");
  } else if (placed) {
    tft.setTextColor(ST77XX_YELLOW);
    tft.setTextSize(3);
    tft.setCursor(8, 112);
    tft.print((const char *)(loc["rack"] | ""));
    const char *side = loc["side"] | "";
    int y = 146;
    if (side[0]) {
      tft.setCursor(8, y);
      tft.printf("Side %s", side);
      y += 34;
    }
    tft.setCursor(8, y);
    tft.printf("Row %d Slot %d", loc["row"].as<int>(), loc["slot"].as<int>());
  } else {
    tft.setTextColor(ST77XX_RED);
    tft.setTextSize(3);
    tft.setCursor(8, 112);
    tft.print("NO FREE SLOT");
    tft.setTextSize(2);
    tft.setCursor(8, 150);
    tft.print("Add a rack on the web page");
  }
  char stateName[27];
  strlcpy(stateName, sp["state"] | "", sizeof(stateName)); // 26 characters fit the width
  tft.setTextColor(ST77XX_CYAN);
  tft.setTextSize(2);
  tft.setCursor(8, 208);
  tft.print(stateName);
  tft.setTextColor(emptyOffered ? ST77XX_RED : DIM);
  tft.setTextSize(1);
  tft.setCursor(8, 230);
  if (emptyOffered) {
    tft.print("EMPTY? Press the knob to archive it");
  } else {
    tft.print(stateCount > 0 ? "Turn the knob to change the state" : (const char *)(doc["message"] | ""));
  }
  showingResult = true;
  idleDirty = true;
  resultAt = millis();
  liveShown = LONG_MIN;
  drawLiveWeight(lastGrams);
}

// ---------- tag reading ----------

static void hmacSha256(const uint8_t *key, size_t keyLen, const uint8_t *in, size_t inLen, uint8_t out[32]) {
  // HMAC built from plain SHA-256: newer mbedTLS no longer offers its HMAC
  // calls to applications.
  const mbedtls_md_info_t *info = mbedtls_md_info_from_type(MBEDTLS_MD_SHA256);
  uint8_t k[64] = {0}, pad[64], inner[32];
  if (keyLen > sizeof(k)) mbedtls_md(info, key, keyLen, k);
  else memcpy(k, key, keyLen);
  mbedtls_md_context_t ctx;
  mbedtls_md_init(&ctx);
  mbedtls_md_setup(&ctx, info, 0);
  for (int i = 0; i < 64; i++) pad[i] = k[i] ^ 0x36;
  mbedtls_md_starts(&ctx);
  mbedtls_md_update(&ctx, pad, sizeof(pad));
  mbedtls_md_update(&ctx, in, inLen);
  mbedtls_md_finish(&ctx, inner);
  for (int i = 0; i < 64; i++) pad[i] = k[i] ^ 0x5c;
  mbedtls_md_starts(&ctx);
  mbedtls_md_update(&ctx, pad, sizeof(pad));
  mbedtls_md_update(&ctx, inner, sizeof(inner));
  mbedtls_md_finish(&ctx, out);
  mbedtls_md_free(&ctx);
}

// HKDF-SHA256 with the tag UID as input keying material, as documented by
// the Bambu-Research-Group RFID-Tag-Guide. Yields one 6-byte A-key per sector.
static void deriveKeys(const uint8_t *uid, uint8_t uidLen, uint8_t keys[16][6]) {
  static const uint8_t salt[16] = {0x9a, 0x75, 0x9c, 0xf2, 0xc4, 0xf7, 0xca, 0xff,
                                   0x22, 0x2c, 0xb9, 0x76, 0x9b, 0x41, 0xbc, 0x96};
  static const uint8_t info[7] = {'R', 'F', 'I', 'D', '-', 'A', 0};
  uint8_t prk[32], okm[96], t[32], buf[32 + sizeof(info) + 1];
  hmacSha256(salt, sizeof(salt), uid, uidLen, prk);
  size_t tLen = 0;
  for (uint8_t i = 0; i < 3; i++) {
    memcpy(buf, t, tLen);
    memcpy(buf + tLen, info, sizeof(info));
    buf[tLen + sizeof(info)] = i + 1;
    hmacSha256(prk, sizeof(prk), buf, tLen + sizeof(info) + 1, t);
    tLen = 32;
    memcpy(okm + i * 32, t, 32);
  }
  memcpy(keys, okm, 96);
}

// Reads the data sectors into dump. Returns false if the tag moved away or
// did not accept the derived keys (i.e. it is not a Bambu tag).
static bool readTag(uint8_t *uid, uint8_t uidLen, uint8_t *dump) {
  uint8_t keys[16][6];
  deriveKeys(uid, uidLen, keys);
  for (uint8_t sector = 0; sector < SECTORS_TO_READ; sector++) {
    uint8_t first = sector * 4;
    if (!nfc.mifareclassic_AuthenticateBlock(uid, uidLen, first, 0, keys[sector])) return false;
    for (uint8_t b = first; b < first + 4; b++) {
      if (!nfc.mifareclassic_ReadDataBlock(b, dump + b * 16)) return false;
    }
  }
  return true;
}

// ---------- scale ----------

static bool scaleAnswers = false; // the amplifier gave a reading last time
static float readGrams(uint8_t samples = 3) {
  scaleAnswers = scale.wait_ready_timeout(500);
  if (!scaleAnswers) return 0;
  return scale.get_units(samples);
}

// Tells the server what is on the platform, for the kiosk: at once when the
// reading changes by a gram, though no more than once a second, and every
// two seconds besides so the server knows the reading is current. The answer
// says when the kiosk has asked for the scale to be zeroed.
static void reportWeight(float grams) {
  static long sent = LONG_MIN;
  static uint32_t sentAt = 0, quietUntil = 0;
  if (!scaleAnswers || WiFi.status() != WL_CONNECTED) return;
  uint32_t now = millis();
  long g = lroundf(grams);
  if ((int32_t)(now - quietUntil) < 0) return;
  if (sent != LONG_MIN && now - sentAt < (g != sent ? 1000UL : 2000UL)) return;
  HTTPClient http;
  http.setConnectTimeout(1000);
  http.setTimeout(1500);
  http.begin(String(SERVER_URL) + "/api/station/weight");
  http.addHeader("Content-Type", "application/json");
  if (strlen(STATION_TOKEN) > 0) http.addHeader("Authorization", String("Bearer ") + STATION_TOKEN);
  int code = http.POST(String("{\"weight_g\":") + g + "}");
  String answer = code == 200 ? http.getString() : String();
  http.end();
  sent = g;
  sentAt = millis();
  if (answer.indexOf("\"zero\":true") >= 0) {
    logf("scale: zeroed from the kiosk at %ld g\n", g);
    scale.tare(10);
    beep(2000, 60);
    sent = LONG_MIN; // report the new reading at once
  }
  // a server that is away or too old to take readings is left alone for a while
  if (code != 200) quietUntil = sentAt + 30000;
}

// Waits for the reading to settle (four in a row within 3 g) or 5 s.
static float stableGrams() {
  float last = readGrams();
  uint8_t steady = 0;
  uint32_t start = millis();
  while (steady < 4 && millis() - start < 5000) {
    delay(120);
    float g = readGrams();
    steady = fabsf(g - last) <= 3.0f ? steady + 1 : 0;
    last = g;
  }
  return last;
}

// Takes out slow drift: with nothing on the platform, a small steady
// reading is the scale's zero having moved, so it is zeroed again.
static void autoZero(float g) {
#if AUTO_ZERO_MAX_G > 0
  static uint32_t since = 0;
  static float ref = 0;
  if (fabsf(g) > AUTO_ZERO_MAX_G || fabsf(g - ref) > 1.5f) {
    ref = g;
    since = millis();
    return;
  }
  if (millis() - since > 20000 && fabsf(g) >= 0.5f) {
    scale.tare(10);
    ref = 0;
    since = millis();
  }
#endif
}

static void calibrate() {
  message("Calibrate", ST77XX_CYAN, "Clear the platform", "Zeroing in 3 s");
  delay(3000);
  scale.set_scale(1.0f);
  scale.tare(20);
  char line[40];
  snprintf(line, sizeof(line), "Place %d g", (int)CAL_WEIGHT_G);
  message("Calibrate", ST77XX_CYAN, line, "Reading in 8 s");
  delay(8000);
  float raw = scale.get_units(20);
  if (fabsf(raw) < 1000) {
    scale.set_scale(calFactor);
    message("Calibrate", ST77XX_RED, "No weight seen", "Check load cell wiring");
    delay(4000);
    return;
  }
  calFactor = raw / CAL_WEIGHT_G;
  scale.set_scale(calFactor);
  prefs.putFloat("cal", calFactor);
  message("Calibrate", ST77XX_GREEN, "Saved", "Remove the weight");
  delay(3000);
  scale.tare(20);
}

static void handleButton() {
  if (digitalRead(PIN_BUTTON) == HIGH) return;
  uint32_t start = millis();
  while (digitalRead(PIN_BUTTON) == LOW && millis() - start < 2000) delay(10);
  if (millis() - start >= 2000) {
    calibrate();
  } else {
    scale.tare(15);
  }
  showingResult = false;
  idleDirty = true;
  while (digitalRead(PIN_BUTTON) == LOW) delay(10);
}

// ---------- server ----------

static void ensureWifi() {
  if (WiFi.status() == WL_CONNECTED) return;
  WiFi.begin(WIFI_SSID, WIFI_PASSWORD);
  uint32_t start = millis();
  while (WiFi.status() != WL_CONNECTED && millis() - start < 15000) delay(200);
  if (WiFi.status() == WL_CONNECTED) {
    logf("wifi: connected to %s as %s, %d dBm\n", WIFI_SSID, WiFi.localIP().toString().c_str(), WiFi.RSSI());
  } else {
    logf("wifi: not connected to %s, status %d\n", WIFI_SSID, (int)WiFi.status());
  }
}

// What is on the reader, as it goes in a scan: the blocks of a Bambu Lab
// tag, or the number of a plain NFC sticker.
static String tagField;

static void setTagBlocks(const uint8_t *dump) {
  static const char hexChars[] = "0123456789abcdef";
  tagField.reserve(BLOCKS_TO_READ * 32 + 16);
  tagField = "\"blocks\":\"";
  for (uint16_t i = 0; i < BLOCKS_TO_READ * 16; i++) {
    tagField += hexChars[dump[i] >> 4];
    tagField += hexChars[dump[i] & 0x0f];
  }
  tagField += "\"";
}

static void setTagSticker(const uint8_t *uid, uint8_t uidLen) {
  static const char hexChars[] = "0123456789abcdef";
  tagField = "\"uid\":\"";
  for (uint8_t i = 0; i < uidLen; i++) {
    tagField += hexChars[uid[i] >> 4];
    tagField += hexChars[uid[i] & 0x0f];
  }
  tagField += "\"";
}

// Sends a scan of the tag last set. stateId >= 0 re-sends the same placement with the state the
// user picked on the knob; archive re-sends it asking for an empty roll to be
// retired. Returns true when the server answered with a result.
static bool sendScan(float grams, long stateId = -1, bool archive = false) {
  lastGrams = grams;
  String body;
  body.reserve(tagField.length() + 96);
  body = "{";
  body += tagField;
  if (grams >= MIN_WEIGHT_G) {
    body += ",\"weight_g\":";
    body += String(grams, 1);
  }
  if (stateId >= 0) {
    body += ",\"amend\":true,\"state_id\":";
    body += String(stateId);
  }
  if (archive) body += stateId >= 0 ? ",\"archive\":true" : ",\"amend\":true,\"archive\":true";
  if (mode == MODE_RECEIVE) body += ",\"mode\":\"receive\"";
  if (mode == MODE_CHECKOUT) body += ",\"mode\":\"checkout\"";
  body += "}";

  ensureWifi();
  if (WiFi.status() != WL_CONNECTED) {
    message("No WiFi", ST77XX_RED, "Scan not sent", WIFI_SSID);
    logf("scan: not sent, no WiFi\n");
    return false;
  }
  HTTPClient http;
  http.setTimeout(8000);
  http.begin(String(SERVER_URL) + "/api/station/scan");
  http.addHeader("Content-Type", "application/json");
  if (strlen(STATION_TOKEN) > 0) http.addHeader("Authorization", String("Bearer ") + STATION_TOKEN);
  int code = http.POST(body);
  String payload = code > 0 ? http.getString() : String();
  http.end();
  logf("scan: %.1f g sent, server answered %d %s\n", grams, code, code == 200 ? "" : payload.substring(0, 90).c_str());

  JsonDocument doc;
  bool parsed = code > 0 && deserializeJson(doc, payload) == DeserializationError::Ok;
  if (code == 200 && parsed) {
    lastPayload = payload;
    drawResult(doc);
    return true;
  }
  if (code <= 0) {
    message("Server", ST77XX_RED, "Cannot reach server", SERVER_URL);
  } else {
    message("Server", ST77XX_RED, parsed ? String((const char *)(doc["error"] | "error")) : String("HTTP ") + code);
  }
  return false;
}

static void redrawResult() {
  JsonDocument doc;
  if (deserializeJson(doc, lastPayload) == DeserializationError::Ok) drawResult(doc);
}

// Shows the states as a list the knob scrolls through. Returns the id of
// the one confirmed with a press, or -1 if the knob is left alone for 8 s.
static long chooseState(int32_t firstMove) {
  const uint8_t rows = 9, rowH = 22;
  int sel = 0;
  for (uint8_t i = 0; i < stateCount; i++) {
    if (states[i].id == currentState) sel = i;
  }
  sel = constrain(sel + firstMove, 0, stateCount - 1);
  header("Roll state", ST77XX_CYAN);
  tft.setTextWrap(false);
  tft.setTextSize(2);
  int drawn = -1;
  uint32_t lastTouch = millis();
  while (digitalRead(PIN_BUTTON) == LOW) delay(10); // the press that opened the list
  while (millis() - lastTouch < 8000) {
    int32_t d = encoderDelta();
    if (d != 0) {
      sel = constrain(sel + d, 0, stateCount - 1);
      lastTouch = millis();
    }
    if (sel != drawn) {
      int top = constrain(sel - rows / 2, 0, max(0, stateCount - rows));
      for (uint8_t r = 0; r < rows && top + r < stateCount; r++) {
        bool on = top + r == sel;
        tft.fillRect(0, 36 + r * rowH, tft.width(), rowH, on ? ST77XX_YELLOW : BG);
        tft.setTextColor(on ? ST77XX_BLACK : (states[top + r].id == currentState ? ST77XX_CYAN : FG));
        tft.setCursor(8, 39 + r * rowH);
        char name[27];
        strlcpy(name, states[top + r].name, sizeof(name));
        tft.print(name);
      }
      drawn = sel;
    }
    if (digitalRead(PIN_BUTTON) == LOW) {
      delay(30);
      while (digitalRead(PIN_BUTTON) == LOW) delay(10);
      return states[sel].id;
    }
    delay(15);
  }
  return -1;
}

// ---------- main ----------

void setup() {
  Serial.begin(115200);
#if ARDUINO_USB_CDC_ON_BOOT
  Serial0.begin(115200);
#endif
  pinMode(PIN_BUTTON, INPUT_PULLUP);
  pinMode(PIN_ENC_A, INPUT_PULLUP);
  pinMode(PIN_ENC_B, INPUT_PULLUP);
  attachInterrupt(digitalPinToInterrupt(PIN_ENC_A), onEncoder, FALLING);
#if PIN_TFT_BL >= 0
  pinMode(PIN_TFT_BL, OUTPUT);
  digitalWrite(PIN_TFT_BL, HIGH);
#endif

  SPI.begin(PIN_TFT_SCK, -1, PIN_TFT_MOSI, PIN_TFT_CS);
  tft.init(240, 320);
  tft.setRotation(TFT_ROTATION); // landscape, 320x240
  message("Starting", ST77XX_CYAN, "Connecting to WiFi", WIFI_SSID);

  prefs.begin("station");
  calFactor = prefs.getFloat("cal", calFactor);
  scale.begin(PIN_HX711_DOUT, PIN_HX711_SCK);
  scale.set_scale(calFactor);
  if (scale.wait_ready_timeout(2000)) scale.tare(15);

  Wire.begin(PIN_I2C_SDA, PIN_I2C_SCL);
  nfc.begin();
  nfcOk = nfc.getFirmwareVersion() != 0;
  if (nfcOk) nfc.SAMConfig();

  WiFi.mode(WIFI_STA);
  ensureWifi();
  beep(1800, 80); // start-up chirp: two rising notes
  delay(110);
  beep(2600, 120);
  logf("start: reader %s, scale %s\n", nfcOk ? "found" : "not found", scale.is_ready() ? "answering" : "silent");
  if (!nfcOk) {
    message("Reader", ST77XX_RED, "PN532 not found", "Check wiring and its I2C switches");
    delay(5000);
  }
}

void loop() {
  handleButton();

  // With nothing on the platform the knob picks the mode: one step right
  // of normal for receiving a shipment, one step left for taking rolls out.
  int32_t turned = encoderDelta();
  if (turned != 0) {
    int8_t next = constrain(mode + (turned > 0 ? 1 : -1), MODE_CHECKOUT, MODE_RECEIVE);
    if (next != mode) {
      mode = next;
      modeTouched = millis();
      showingResult = false;
      idleDirty = true;
      beep(1800, 30);
    }
  }
  if (mode != MODE_NORMAL && millis() - modeTouched > RECEIVE_TIMEOUT_MS) {
    mode = MODE_NORMAL;
    idleDirty = true;
  }

  uint8_t uid[7], uidLen = 0;
  if (!nfcOk || !nfc.readPassiveTargetID(PN532_MIFARE_ISO14443A, uid, &uidLen, 150)) {
    float g = readGrams(1);
    autoZero(g);
    drawIdle(g);
    reportWeight(g);
    return;
  }

  static uint8_t dump[BLOCKS_TO_READ * 16];
  logf("tag: seen, id %d bytes\n", uidLen);
  if (uidLen == 7) {
    // A plain NFC sticker (NTAG and the like), for a roll that is not
    // Bambu Lab's: its number alone stands for the roll. Bambu Lab's tags
    // have four-byte numbers, so one of those read badly never lands here.
    setTagSticker(uid, uidLen);
    logf("tag: plain sticker\n");
  } else if (!readTag(uid, uidLen, dump)) {
    logf("tag: could not be read (moved away, or its keys were refused)\n");
    // Either the tag slipped out of range mid-read or it is not a Bambu tag.
    message("Tag", ST77XX_ORANGE, "Could not read tag", "Hold the spool still, or not a tag it knows");
    beep(400, 250);
    delay(1500);
    return;
  } else {
    setTagBlocks(dump);
  }

  logf("tag: read\n");
  beep(2400, 40); // tag read
  message("Weighing", ST77XX_CYAN, "Hold still...");
  modeTouched = millis(); // a scan keeps the mode alive
  encoderDelta();
  lastScanOk = sendScan(stableGrams());
  beep(lastScanOk ? 3000 : 400, lastScanOk ? 90 : 500);

  // Leave the result up until the spool has been lifted off, so one
  // placement is one scan. Meanwhile a turn or press of the knob opens the
  // list of states; picking one re-sends this same scan with it.
  uint8_t misses = 0;
  while (misses < 3) {
    if (nfc.readPassiveTargetID(PN532_MIFARE_ISO14443A, uid, &uidLen, 150)) {
      misses = 0;
    } else {
      misses++;
    }
    int32_t turned = encoderDelta();
    if (lastScanOk && emptyOffered && turned == 0 && digitalRead(PIN_BUTTON) == LOW) {
      // A press on an empty roll archives it; turning still opens the states.
      while (digitalRead(PIN_BUTTON) == LOW) delay(10);
      message("Saving", ST77XX_CYAN, "Archiving...");
      if (!sendScan(lastGrams, -1, true)) {
        delay(2000);
        redrawResult();
      }
      beep(1200, 200);
      encoderDelta();
      misses = 0;
    } else if (lastScanOk && stateCount > 0 && (turned != 0 || digitalRead(PIN_BUTTON) == LOW)) {
      long pick = chooseState(turned);
      if (pick < 0 || pick == currentState) {
        redrawResult();
      } else {
        message("Saving", ST77XX_CYAN, "Updating state...");
        if (!sendScan(lastGrams, pick)) {
          delay(2000);
          redrawResult();
        }
      }
      encoderDelta();
      misses = 0;
    }
    float g = readGrams(1);
    drawLiveWeight(g);
    reportWeight(g);
    delay(50);
  }
  resultAt = millis();
}
