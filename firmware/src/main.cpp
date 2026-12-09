// Filament station firmware.
//
// Put a spool on the platform: the PN532 reads its tag, the load cell weighs
// it, both go to the inventory server, and the display shows where the spool
// belongs. The server also picks the state the roll is probably in (wrapped,
// bagged, bare...); turn the knob to choose another and press to confirm.
//
// With nothing on the platform, turning the knob switches between normal use
// (rolls coming back from the printer) and receiving a shipment (new rolls).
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
static bool receiveMode = false;
static uint32_t modeTouched = 0;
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

static void drawIdle(float grams) {
  // A result stays up for a minute after the spool is lifted, so it can be
  // read on the way to the rack.
  if (showingResult && millis() - resultAt < 60000) return;
  showingResult = false;
  if (idleDirty) {
    if (receiveMode) {
      header("Receiving shipment", ST77XX_ORANGE);
    } else {
      header("Ready", ST77XX_GREEN);
    }
    tft.setTextColor(DIM);
    tft.setTextSize(1);
    tft.setCursor(8, 180);
    tft.print(receiveMode ? "Turn the knob back for normal use." : "Turn the knob to receive a shipment.");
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
  if (placed) {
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
  tft.setTextColor(DIM);
  tft.setTextSize(1);
  tft.setCursor(8, 230);
  tft.print(stateCount > 0 ? "Turn the knob to change the state" : (const char *)(doc["message"] | ""));
  showingResult = true;
  idleDirty = true;
  resultAt = millis();
}

// ---------- tag reading ----------

static void hmacSha256(const uint8_t *key, size_t keyLen, const uint8_t *in, size_t inLen, uint8_t out[32]) {
  mbedtls_md_hmac(mbedtls_md_info_from_type(MBEDTLS_MD_SHA256), key, keyLen, in, inLen, out);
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

static float readGrams(uint8_t samples = 3) {
  if (!scale.wait_ready_timeout(500)) return 0;
  return scale.get_units(samples);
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
}

// Sends a scan. stateId >= 0 re-sends the same placement with the state the
// user picked on the knob. Returns true when the server answered with a result.
static bool sendScan(const uint8_t *dump, float grams, long stateId = -1) {
  lastGrams = grams;
  static const char hexChars[] = "0123456789abcdef";
  String body;
  body.reserve(BLOCKS_TO_READ * 32 + 64);
  body = "{\"blocks\":\"";
  for (uint16_t i = 0; i < BLOCKS_TO_READ * 16; i++) {
    body += hexChars[dump[i] >> 4];
    body += hexChars[dump[i] & 0x0f];
  }
  body += "\"";
  if (grams >= MIN_WEIGHT_G) {
    body += ",\"weight_g\":";
    body += String(grams, 1);
  }
  if (stateId >= 0) {
    body += ",\"amend\":true,\"state_id\":";
    body += String(stateId);
  }
  if (receiveMode) body += ",\"mode\":\"receive\"";
  body += "}";

  ensureWifi();
  if (WiFi.status() != WL_CONNECTED) {
    message("No WiFi", ST77XX_RED, "Scan not sent", WIFI_SSID);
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
  pinMode(PIN_BUTTON, INPUT_PULLUP);
  pinMode(PIN_ENC_A, INPUT_PULLUP);
  pinMode(PIN_ENC_B, INPUT_PULLUP);
  attachInterrupt(digitalPinToInterrupt(PIN_ENC_A), onEncoder, FALLING);
  pinMode(PIN_TFT_BL, OUTPUT);
  digitalWrite(PIN_TFT_BL, HIGH);

  SPI.begin(PIN_TFT_SCK, -1, PIN_TFT_MOSI, PIN_TFT_CS);
  tft.init(240, 320);
  tft.setRotation(1); // landscape, 320x240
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
  if (!nfcOk) {
    message("Reader", ST77XX_RED, "PN532 not found", "Check wiring and its I2C switches");
    delay(5000);
  }
}

void loop() {
  handleButton();

  // With nothing on the platform the knob picks the mode: clockwise for
  // receiving a shipment, back for normal use.
  int32_t turned = encoderDelta();
  if (turned != 0 && (turned > 0) != receiveMode) {
    receiveMode = turned > 0;
    modeTouched = millis();
    showingResult = false;
    idleDirty = true;
  }
  if (receiveMode && millis() - modeTouched > RECEIVE_TIMEOUT_MS) {
    receiveMode = false;
    idleDirty = true;
  }

  uint8_t uid[7], uidLen = 0;
  if (!nfcOk || !nfc.readPassiveTargetID(PN532_MIFARE_ISO14443A, uid, &uidLen, 150)) {
    drawIdle(readGrams(1));
    return;
  }

  static uint8_t dump[BLOCKS_TO_READ * 16];
  if (uidLen != 4 || !readTag(uid, uidLen, dump)) {
    // Either the tag slipped out of range mid-read or it is not a Bambu tag.
    message("Tag", ST77XX_ORANGE, "Could not read tag", "Hold the spool still, or not a Bambu spool");
    delay(1500);
    return;
  }

  message("Weighing", ST77XX_CYAN, "Hold still...");
  modeTouched = millis(); // a scan keeps receive mode alive
  encoderDelta();
  lastScanOk = sendScan(dump, stableGrams());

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
    if (lastScanOk && stateCount > 0 && (turned != 0 || digitalRead(PIN_BUTTON) == LOW)) {
      long pick = chooseState(turned);
      if (pick < 0 || pick == currentState) {
        redrawResult();
      } else {
        message("Saving", ST77XX_CYAN, "Updating state...");
        if (!sendScan(dump, lastGrams, pick)) {
          delay(2000);
          redrawResult();
        }
      }
      encoderDelta();
      misses = 0;
    }
    delay(100);
  }
  resultAt = millis();
}
