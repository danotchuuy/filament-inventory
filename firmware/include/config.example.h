// Copy this file to config.h and fill it in. config.h is git-ignored.
#pragma once

#define WIFI_SSID "your-wifi"
#define WIFI_PASSWORD "your-password"

// Where the inventory server runs. Plain http on your LAN.
#define SERVER_URL "http://192.168.1.10:8080"
// Must match the server's STATION_TOKEN. Leave empty if the server has none.
#define STATION_TOKEN ""

// The known weight you will use for calibration (hold the button 2 s).
#define CAL_WEIGHT_G 1000.0f
// Below this the platform counts as empty and the scan is sent without a
// weight, which just looks the spool up.
#define MIN_WEIGHT_G 30.0f

// ---- Pins (ESP32-S3-DevKitC-1) ----
#define PIN_I2C_SDA 6 // PN532 SDA
#define PIN_I2C_SCL 7 // PN532 SCL
#define PIN_PN532_IRQ 1 // not read; the wire is optional
#define PIN_PN532_RST 2 // pulsed at start-up; the wire is optional

#define PIN_HX711_DOUT 4
#define PIN_HX711_SCK 5

// The display's six signals are on six neighbouring pins, in the order of its
// header (SCL, SDA, RST, DC, CS, BL), so one ribbon plugs straight across.
#define PIN_TFT_SCK 9
#define PIN_TFT_MOSI 10
#define PIN_TFT_CS 13
#define PIN_TFT_DC 12
#define PIN_TFT_RST 11
#define PIN_TFT_BL 14 // backlight; -1 if your display has no BL pin
// Which way up the picture is. 1: the display's header is on the left as you
// read it (how the enclosure's cover holds it); 3: on the right.
#define TFT_ROTATION 1

// Rotary encoder (EC11 type), common pin to GND. Turning it after a scan
// picks the roll's state; its push switch confirms. With nothing on the
// platform, a short press zeroes the scale and a 2 s hold calibrates it.
#define PIN_ENC_A 16  // CLK
#define PIN_ENC_B 17  // DT
#define PIN_BUTTON 15 // SW

// The RGB light on the dev board shows the station's state: dim green when
// idle, blue while busy, green for a good scan, amber or red for trouble,
// purple while receiving a shipment, yellow while checking rolls out.
// GPIO 48 on most boards, 38 on the v1.1 board; -1 to leave it off.
#define STATUS_LED_PIN 48

// Passive piezo buzzer, other leg to GND. -1 if you have none.
#define PIN_BUZZER 18

// With no spool on it, the platform is re-zeroed whenever it has read a
// steady weight within this many grams of zero for 20 s, which takes out
// drift as the room warms and cools. 0 turns this off.
#define AUTO_ZERO_MAX_G 25
