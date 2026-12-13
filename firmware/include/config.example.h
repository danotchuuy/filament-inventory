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
#define PIN_I2C_SDA 8 // PN532 SDA
#define PIN_I2C_SCL 9 // PN532 SCL
#define PIN_PN532_IRQ 6 // not read; the wire is optional
#define PIN_PN532_RST 7 // pulsed at start-up; the wire is optional

#define PIN_HX711_DOUT 4
#define PIN_HX711_SCK 5

#define PIN_TFT_SCK 12
#define PIN_TFT_MOSI 11
#define PIN_TFT_CS 10
#define PIN_TFT_DC 13
#define PIN_TFT_RST 14
#define PIN_TFT_BL -1 // backlight pin, for displays that have one (try 21)
// Which way up the picture is. 3: the display's header is on the left as you
// read it (how the enclosure's cover holds it); 1: on the right.
#define TFT_ROTATION 3

// Rotary encoder (EC11 type), common pin to GND. Turning it after a scan
// picks the roll's state; its push switch confirms. With nothing on the
// platform, a short press zeroes the scale and a 2 s hold calibrates it.
#define PIN_ENC_A 16  // CLK
#define PIN_ENC_B 17  // DT
#define PIN_BUTTON 15 // SW

// Passive piezo buzzer, other leg to GND. -1 if you have none.
#define PIN_BUZZER 18

// With no spool on it, the platform is re-zeroed whenever it has read a
// steady weight within this many grams of zero for 20 s, which takes out
// drift as the room warms and cools. 0 turns this off.
#define AUTO_ZERO_MAX_G 25
