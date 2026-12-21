# filament-inventory

Track where your Bambu Lab filament spools are stored and how much is left on each.

Put a spool on the station: it reads the spool's RFID tag, weighs it, and shows where it goes ("Rack 1 / Side A / Row 2 / Slot 3"). A web page answers "do I have 180 g of PLA Basic in green, and where is it?" and keeps track of bare refills separately from loaded spools.

There are two parts:

- **Server** (`cmd/`, `internal/`): a single Go binary with an SQLite database and the web page. Runs in Docker.
- **Station** (`firmware/`): an ESP32-S3 with a PN532 reader, an HX711 load cell and a 2" display. It only reads, weighs, posts to the server and displays the answer.

## Run the server

```sh
docker compose up -d
```

This pulls `danotchuuy/filament-inventory:latest` from Docker Hub (linux/amd64). Add `--build` to build from this checkout instead.

Open `http://<host>:8080`. The database lives in the `filament-data` volume.

| Variable | Default | Meaning |
| --- | --- | --- |
| `ADDR` | `:8080` | Listen address |
| `DB_PATH` | `/data/filament.db` | SQLite file |
| `STATION_TOKEN` | empty | If set, the station must send it as a bearer token |

The web page and its API have no login. Keep the server on your LAN or put it behind a reverse proxy that adds one.

Without Docker: `go run ./cmd/filament-inventory` (Go 1.26, no C compiler needed). Reading invoice PDFs needs `pdftotext` (package `poppler-utils`) on the PATH; the Docker image includes it.

### Image tags

Every release is pushed to Docker Hub under three tags: the exact version (`0.1.0`), the minor line (`0.1`) and `latest`. Exact version tags are never overwritten, so update checkers such as Watchtower, Diun or Renovate see a new tag when there is a new release. The running version is shown at the bottom of the web page and at `/api/version`.

To publish a release, bump `VERSION`, commit, and run `scripts/release-image.sh`.

## Try it without hardware

1. On **Racks**, add a rack for spools (name, sides such as `A, B`, rows, slots per row) and one for refills.
2. On **Station**, use **Simulate a scan**. A new 1 kg spool on a 250 g reusable spool reads about 1250 g; a new refill reads about 1035 g.
3. On **Find filament**, pick the filament and enter the grams from the slicer. Or pick a type ("Any PETG", "Any PLA Matte") to be shown a roll of it in any colour: rolls with enough come best first, a dry roll before one due for drying, then one already in the printer, a spool before a bare refill, an opened roll before a wrapped one, and the emptiest that still covers the job. Without grams it lists every roll of the type.

Simulated scans take the same code path as real ones.

## How it works

- **Identity.** Both tags on a spool carry the same tray UID, which is the spool's key. Either side can be scanned.
- **Remaining filament.** The tag does not record usage, so remaining = scale reading − empty weight. The empty weight depends on the state the roll is in, and the scale cannot tell states apart, so each roll has a **state**: new and wrapped, new and unwrapped, part-used in a bag, bare, and so on. Each state has its own empty weight and says whether the roll is a spool or a refill; an unopened state counts the roll as full and ignores the scale. Edit the states under **Settings** and weigh each one empty on your station: the starting values (250 g spool, 35 g refill core) are estimates.
- **Receiving a shipment.** With nothing on the platform, turn the station's knob clockwise to switch to **Receiving shipment** (turn it back for normal use; it also switches itself off after 15 minutes without a scan). In this mode every roll new to the inventory goes in as wrapped and full. One that matches no waiting purchase is flagged on the display, and a roll already in the inventory is left alone.
- **Taking a roll out.** Turn the knob one step left of normal for **Taking out**. A roll scanned in this mode is marked as in the printer and its rack slot is freed; scanning it again in normal mode puts it back on a rack. The same can be done with **Take to the printer** in a roll's detail view. Both modes fall back to normal after 15 minutes without a scan.
- **Empty rolls.** A roll that weighs in with next to nothing left (15 g by default) is flagged as empty, and a press of the knob archives it. Archiving an empty spool adds one to the count of empty spools on hand, shown on the Inventory page; loading a refill onto a spool takes one off. The Inventory page's **Show** menu lists the rolls that were used up, newest first, with the date each was archived, how long it was in use and what it cost; **All archived** adds the ones archived with filament left.
- **Choosing the state.** In normal use the server works the state out on each scan. A roll that weighs at least 15 g less than last time has been on the printer, so it becomes the first part-used state. A roll new to the inventory is "wrapped" if it matches a waiting purchase; otherwise a spool is taken to be part-used. In every other case the roll keeps the state it was last in. The station shows the state under the location. Turn the knob to pick another and press to confirm; the same weighing is re-sent with the new state. It can also be changed in the roll's detail view.
- **Placement.** A rack holds spools, refills, or both. A spool seen for the first time gets the first free slot in a rack that takes its kind, in the order racks were added; what a rack holds can be changed later on the Racks page. It keeps that slot while it is out being printed, so scanning it again sends it back to the same place. Archiving a used-up spool frees the slot.
- **Scan without weight.** If the platform reads under 30 g the scan only looks the spool up. Hold a tag to the reader to ask "where does this go?".
- **Refills.** The tag does not say whether a roll is a bare refill, so for a roll with no purchase to go by, a first scan weighing about nominal + refill core is taken to be a refill and anything else a spool. Correct it with the knob or in the detail view. When you load a refill onto a spool, pick a spool state (or press **Loaded onto a spool**): it moves to a spool slot unless its rack holds both.
- **Rolls that are not Bambu Lab's.** Stick a plain NFC sticker (NTAG213 or NTAG215, the common round ones) on the roll and put it on the station. A sticker carries nothing but its own number, so the first scan makes a roll called "Unnamed roll"; open it on the Inventory page and fill in the filament, material, colour, the weight it was sold as and its temperatures. After that it is weighed, placed and tracked like any other. Only stickers with a seven-byte number are taken this way, which is what NTAG ones have; Bambu Lab's tags have four-byte numbers, so a Bambu Lab tag read badly is never mistaken for one. The printer cannot read these stickers: in its filament unit such a roll shows as a slot it cannot read, and the roll's **Move to** menu says which slot it is in.
- **Do I have enough.** Spools are matched on filament type and tag colour. The emptiest spool that still covers the job is offered first so part-used spools get finished. If no loaded spool is enough it says whether a refill is, or whether only the combined stock is.

### Measured weights

Readings from the station's own scale, to set the states' empty weights from. The defaults (250 g spool, 35 g refill core) are the nominal figures, not these.

| On the scale | Reading |
| --- | --- |
| Empty reusable spool, no cardboard core | 222 g |
| Aftermarket bag with its desiccant pack | 4 g |
| New 1 kg refill on a fresh spool | 1313 g |
| New 1 kg refill in its cover | 1129 g |

What follows, taking a new refill to hold exactly 1000 g: cardboard core 91 g (1313 − 222 − 1000, so any overfill counts as core), the refill's cover 38 g (1129 − 1091). That gives these empty weights:

| State | Empty weight |
| --- | --- |
| Spool, no cover | 313 g |
| Spool, aftermarket bag | 317 g |
| Refill, unwrapped | 91 g |
| Refill, wrapped | 129 g |

A new spool in its factory wrapping has not been weighed.

- **Check a model.** Paste a MakerWorld model link on **Check a Model**. The server reads the model's print profiles, adds up the grams of each filament across the selected ones, and matches each against stock of the same material by colour nearness (the designer's slicer colours are rarely an exact Bambu colour, so check the swatches). Whatever is missing or short goes into a list to order. If the linked profile is one part of a set ("1/2 …", "2/2 …"), the other parts for the same printer are selected with it. When the model has a ready-to-build kit, its filament list names the exact store filaments (for example "PLA Matte, Matte Terracotta (11203)", code `A01-R2`). That code is the variant id on a spool's tag, so stock is matched by code first, with near colours offered as substitutes, and the order list uses the real names with store links. The kit gives no amounts, so each kit filament is tied to a sliced colour to get its grams: by tag colour when you own one, otherwise by the colour words in its name. Rolls on the Purchases page that are bought but not scanned in yet count as well: a kit filament with the same code already on order is shown as "On order" and left off the list to buy. This uses the JSON endpoint MakerWorld's own pages call, which is not a documented API and may change or start refusing requests. **Match stock by** sets how strict that is: *Exact filament* counts only the filament the model names (for a colour with no named filament, only a close colour) and lists near misses as possible substitutes; *Close colour* also counts a similar colour of the same material and leaves it off the order list. Where the roll a filament would come from has a known price, in stock or on order, the page shows what that filament costs for the print and a total.

- **Purchases and cost.** On **Purchases**, upload a Bambu Lab invoice PDF (or paste invoice text, or type the lines in). The server reads the filament lines for you to check, then saves them as an order. Rolls you have bought but not scanned yet sit in a "waiting to be scanned" list. When a new spool is scanned, the oldest waiting roll with the same tag code (the start of the store SKU, like `A00-K0`) comes off the list and the spool takes its cost; if the invoice says "Refill", that also settles the spool-or-refill question. Each spool then shows what it cost and the value of the filament left on it. **Packs and mystery boxes.** An invoice line that names no single filament (a multi-roll starter pack, a mystery box) becomes a box. A pack's roll count comes from its SKU; a mystery box's is unknown until you enter it or press **Box is empty**. What a box holds is read from the filament types in its name and variant ("Inc. Beginner PETG" holds PETG). While the station is in Receiving shipment mode, a new roll that no order names goes to the oldest open box that holds its material, and the box's price, less any amount you mark as not filament, is shared equally among its rolls. Rolls in a box do not count as incoming on Check a Model, since nobody knows what they are until scanned.

A waiting roll that the reader cannot see through its wrapping (the metallised bags on PLA-CF, for one) can be put in a rack with **Place**: it joins the inventory as unopened and full, marked "not scanned", and the first scan of its tag later takes over that record, keeping its slot and cost. The uploaded PDF is kept in the data volume and linked from its order. A roll's cost is what was paid for it: the line's subtotal after discount plus its tax, divided by the quantity. Lines that are not filament (kits, empty spools) are left out and listed, and a warning appears if the lines do not add up to the invoice total. The reader is tested against one real Bambu Lab US invoice; check the lines it finds, especially for other regions.

Colour names are a rough guess from the tag's RGB value (the tag has no name). Edit them in the detail view.

## Keeping stock

- **To Order.** Set how much of each filament to keep on hand. The page lists every filament below its minimum and how many 1 kg rolls would cover the gap, after counting rolls already waiting on the Purchases page.
- **Usage.** Each month's use by filament, in grams and cost: the drop between one weighing of a roll and its next. It starts from the first weighing made with version 0.9.
- **Drying.** A roll's detail view shows the drying temperature and time from its tag and has a **Dried today** button. Each open roll carries a moisture count: the time it has spent in air at 50% humidity, or the equal of it, since it was opened or last dried. It is flagged as needing drying when the count passes the limit for its material.
  - Time in an unopened state, or in a state marked **Kept dry** in Settings (a vacuum bag with desiccant), adds nothing.
  - Time in the printer adds by the humidity the filament unit reports for the roll's slot: nothing at or below the material's safe humidity, in full at 50%, in proportion between, and up to twice as much above. The last reading is kept while the printer is off. A slot with no reading counts as the room.
  - Time anywhere else counts by the **Room humidity** in Settings (50% until it is set), on the same scale. Nothing measures the room.
  - A drying run in the filament unit takes the count down, a full run by the hours on the roll's tag clearing it and marking the roll dried.
  - The limit in Settings is the days PETG may spend in air at 50% humidity (30 by default). The others scale from it. These are rules of thumb, not manufacturers' figures:

    | Material | Safe humidity | Days at 50% humidity |
    |---|---|---|
    | Nylon (PA, PPA), PVA, BVOH | 10% | 2 |
    | TPU, PC | 15% | 7 |
    | PETG, PET | 20% | 30 |
    | ABS, ASA, PPS | 25% | 45 |
    | PLA and anything else | 30% | 90 |
- **Backup.** Settings has a button to download the database. A copy is also written once a day to `backups/` in the data volume, and the last seven are kept. Invoice PDFs are in `invoices/` beside it.
- **Notices.** Settings takes the address of an [ntfy](https://ntfy.sh) topic, or a Discord or Slack webhook, and the server then sends a short message when:
  - a print finishes or stops, with the filament it used;
  - a print pauses, with what the printer reports;
  - a loaded roll will not last the print that has just started;
  - a roll comes due for drying;
  - a zone of the printer's filament unit reaches the humidity set for changing its desiccant (40% by default).

  **Send a test** tries the address. With none set, nothing leaves the server.
- **Will the rolls last.** When a print starts, the server works out what each loaded roll is asked for and compares it with what is left on the roll. The figures come from an uploaded sliced file of the same name, else from the file of that name on the printer's storage, else from MakerWorld. Another loaded roll of the same filament counts towards it, since the printer can carry on from that one. A roll that falls short is named on the Printer page, on the kiosk, and in a notice. A print with no figures to be found is not checked.

### Printer link

Under **Settings → Printer link**, enter the printer's IP address, serial number and LAN access code. The server then listens to the printer's own status feed on the local network (MQTT over TLS on port 8883, read only) and, when a tagged roll appears in an AMS slot, marks it as in the printer with the slot it is in; when it disappears, the mark is removed and the roll has no location until it is next scanned. It acts only on changes, because a printer keeps showing a slot's last roll after it is pulled out, so a roll scanned back at the station stays on its rack.

A loaded roll the inventory does not have is listed with what the printer knows about it and an **Add to inventory** button. The roll is added as in the printer, with its filament details from the printer and its cost if it matches a purchase that was waiting; it has no weight until it is next weighed at the station.

**What a print needs loaded.** The kiosk's idle screen has a button that lists the sliced files (`.gcode.3mf`) on the printer's storage. Pick a file, then a plate, and it lists each filament the plate uses with the grams and what to do: already in the printer and in which slot, which rack slot to fetch it from, or not in stock (with the nearest roll that is). The server reads the file over the printer's file service with the same access code as the status feed, and only reads. A large file takes a while to fetch the first time (about a second per megabyte); the last dozen are remembered. `GET /api/printer/files?path=/` lists a folder and `GET /api/printer/plan?path=/name.gcode.3mf` gives the plates.

Some printers keep their own running count of the grams left in each slot. The H3C does: on the tray for a roll fed through its filament unit, and in a list called `vir_slot` for a roll sitting in the unit but threaded straight to its nozzle like an external spool. On those, a print is charged by how far each slot's count fell between its start and its end, which covers purging and stopped prints. The printer starts the count at a full roll every time a roll is loaded, part-used or not, so the count itself is never taken as what is left: each drop is charged to the roll by the id on its tag, and the roll's own running total, from its last weighing, is what the **Printer** page and the inventory show. Otherwise, when a print started from MakerWorld ends, the link looks up the grams MakerWorld lists for each filament of that profile's plate and takes them off the rolls that fed it. This is an estimate, the designer's slice and not what this printer measured: the roll's remaining weight shows with a ≈ until it is next weighed, which replaces the estimate. A roll that has never been weighed is taken to have started full. The prints are listed on **Usage**.

The **Printer** page shows what the printer is doing, refreshed every few seconds: the job and how far along it is, temperatures, the slot feeding the nozzle, what is loaded, the humidity of the filament unit and any fault codes. With **LAN Only Liveview** switched on in the printer's settings it shows the chamber camera as well, at the camera's full size and rate (1680 × 1080, 30 pictures a second, about 5 MB a second on the network while someone watches): the server converts the printer's video stream with ffmpeg (in the Docker image) while the page is open and stops shortly after it is closed. The printer sends its video in clumps, so the server holds about a quarter of a second of pictures and hands them on at an even pace. `GET /api/printer/camera/stream` is that stream (MJPEG, playable by anything that takes one); `GET /api/printer/camera` is the latest single picture. `/camera.html` is the picture alone on a see-through page, for a browser source in OBS (1680 × 1080) or a window of its own; it starts the stream again if it stops, `?fit=cover` fills the frame by cropping, and `?quiet` keeps its messages off the picture.

For a print sent from a computer, or for your own slice's figures in place of the designer's, upload the print's sliced file on **Usage**: in Bambu Studio slice the plate, then choose **Export plate sliced file** from the arrow beside **Print plate**. The server keeps only the grams per filament from it. A print the printer reports under the same name is charged from the file each time it is printed, ahead of MakerWorld's figures; a print that ended with no figures stays listed until its file is uploaded, there or on the print's own row. **Record a print** counts an uploaded file by hand with the rolls you pick, for a print the link did not see, and **Remove** takes a print back off the rolls.

This follows the layout Bambu Lab printers have used so far. It has been tried against an H3C with its built-in nine-slot AMS and no other model, and others may report their AMS differently; if the slots on the Settings page look wrong, the **Raw report** link there shows what the printer sent. Rolls without a Bambu tag are not seen.

## Build the station

> The firmware has not been compiled or run on hardware yet. Expect to fix small things on first build.

### Parts

| Part | Notes |
| --- | --- |
| ESP32-S3-DevKitC-1 | Any ESP32 works if you change the pins in `config.h` |
| PN532 NFC module | Set its mode switches to I2C: 1 on, 2 off |
| HX711 amplifier + 5 kg bar load cell | 1 g resolution is plenty |
| 2" ST7789 SPI display, 240×320 | The enclosure fits the GMT020-02 board |
| EC11 rotary encoder with push switch, and a knob | Picks the mode and the roll state; also zeroes and calibrates the scale |
| Passive piezo buzzer (optional) | Beeps on a read, a result and an error |

### Wiring

![Wiring diagram](docs/wiring.svg)

| Signal | ESP32-S3 pin |
| --- | --- |
| PN532 SDA / SCL | 6 / 7 |
| HX711 DOUT / SCK | 4 / 5 |
| Display SCL / SDA / RST / DC / CS / BL | 9 / 10 / 11 / 12 / 13 / 14 |
| Rotary encoder CLK / DT / SW (common pins to GND) | 16 / 17 / 15 |
| Piezo buzzer + (other leg to GND) | 18 |

The encoder is wired as a bare 5-pin EC11: the three pins on one side are A, C (common) and B, and the two on the other side are the push switch. C and one switch pin go to GND; no resistors are needed because the firmware enables the ESP32's pull-ups. If turning the knob moves the list the wrong way, swap A and B. If yours is instead a 5-pin breakout board labelled CLK, DT, SW, + and GND, wire CLK to 16, DT to 17, SW to 15, + to 3V3 and GND to GND.

Power everything from 3V3 and GND. All pins are set in `firmware/include/config.h`.

The reader needs only the four wires of its I2C header. Its IRQ and RSTO pins can stay unconnected: the firmware pulses GPIO 2 as a reset at start-up if you do wire RSTO there, and never reads IRQ. Some versions of the display board have no backlight pin (BL), since their backlight is always on; for those, leave GPIO 14 free or set `PIN_TFT_BL` to -1.

The display's six signals are on GPIO 9 to 14, which sit side by side on the board, in the order of the display's header (GND, VCC, SCL, SDA, RST, DC, CS, BL). A ribbon cable from the display therefore plugs its six signal wires straight onto those pins; only the GND and VCC wires go elsewhere, to any G and V pins.

The RGB light on the dev board shows the station's state: dim green when idle, blue while busy, green for a good scan, amber or red for trouble (dim red when idle means no WiFi), purple while receiving a shipment and yellow while checking rolls out. It is on GPIO 48 on most boards and 38 on the v1.1 board (`STATUS_LED_PIN`).

On the 44-pin expansion board each GPIO has its own signal, V and G pins, so every part can take its power beside its signal pins. If the board has a jumper choosing 3.3 V or 5 V for the V pins, set it to 3.3 V.

The tags sit inside the spool's side walls near the hub. Mount the PN532 flat under the weighing platform, off-centre, so a spool laid on its side puts a tag within about 3 cm of it. Fix the reader to the base, not the platform, so its cable does not pull on the load cell. Keep metal away from the antenna.

### Enclosure

`enclosure/station.scad` is a parametric OpenSCAD design with four parts: a base tray, a round weighing platform, a spacer for the load cell, and a sloped front cover holding the display and the rotary encoder (7 mm hole). Set `part` at the top of the file to export each one.

The reader sits in a pocket on its pedestal and screws down through its two mounting holes with M3 screws; set `reader_holes` to where the holes are on your board. The display screws to four standoffs behind its window with M2 × 3 mm screws (1.9 mm holes); the defaults fit the GMT020-02 board (37 × 62 mm, holes 28 × 58 mm apart); for another module set `disp_hole_px`, `disp_hole_py`, the window offset `disp_win_dx` and `disp_post_h`.

The ESP32-S3 sits on its 44-pin expansion board (the 83 × 83 mm "1 into 2" breakout with a DC jack sold in kits with the dev board), which is too large to go under the platform. The front bay is made deep and tall enough to hold it: the board screws to four posts on the right with M3 screws (the 2.9 mm holes let the screws cut their own thread), with the ESP32's USB ports facing an open-bottomed slot in the cover's right side, so the cover lifts off with the cables plugged in. The display is on the left of the cover with the knob in front of it, and the HX711 sits in the bay's back left corner. Two wire passes cross the divider: the left one for the load cell's leads, the right one for the reader's. That keeps every lead short. The posts are 76.2 mm apart each way, the figure most sellers give (one lists 76 × 76.5 mm), so measure your board and set `exp_pitch_x` and `exp_pitch_y` first. The base is 170 × 290 mm and the cover rises to 56 mm; behind its peak it falls away at 45°, staying at least 11 mm clear of a 200 mm spool on the platform, to a strip that sits below the spool's rim. Set `exp_board = false` for a bare dev board in a cradle under the platform, which gives a 170 × 240 mm base and a low cover.

![Assembly with a spool outline](enclosure/assembly.png)

> The parts render as valid solids but have not been printed or test-fitted, and the sizes are typical values for generic modules. Measure your boards and edit the parameters before printing.

Ready-made STLs for the default parameters are in `enclosure/stl/`. To regenerate one after editing: `openscad -D 'part="base"' -o base.stl station.scad`. The platform and spacer print flat without supports. The cover is shaped to print standing on its front face, which is how `cover.stl` is exported: its top falls away at 45° behind the peak, it has no back wall (the base's divider closes it), and its rails and side slot end in 45° slopes. The cover snaps onto the base: three small ridges on its rails click into grooves in the base's side walls, and it pulls straight up to come off. If it is too loose or too tight on your printer, change `snap_in` (0.45 mm by default) and reprint the cover. Printed that way it needs no supports except, at most, under the first 2 mm of its two rounded front corners.

The number that matters most is `tag_radius`: the distance from the spool's centre to its tag. Find it with the reader wired up on the bench before printing the base. In use, the spool lies flat on the platform over the hub boss and you turn it until the tag passes over the ring mark.

You also need four screws for the load cell, about 16 mm long: two M5 socket heads from under the base into the bar's fixed end, and two M4 countersunk ones through the platform and spacer into its free end. If your bar has its threads the other way round, swap `lc_bolt_d` and `lc_plat_bolt_d`.

### Flash

```sh
cd firmware
cp include/config.example.h include/config.h   # then set WiFi and SERVER_URL
pio run -t upload
```

Needs [PlatformIO](https://platformio.org/install/cli).

The station reports its start-up over the board's own USB port at 115200 baud: whether it joined the WiFi and with what address, and whether the reader and scale answered. If the board sits in download mode after flashing through that port ("waiting for download"), press its reset button or unplug it and plug it back in.

### Calibrate the scale

With nothing on the platform, hold the knob in for 2 seconds, clear the platform when asked, then place a known weight (1000 g unless you change `CAL_WEIGHT_G`). The factor is saved on the device. Between rolls the station also re-zeroes itself: with nothing on the platform, a steady reading within 25 g of zero for 20 seconds is taken to be drift and zeroed out, so do not leave small objects on it. A short press zeroes the scale.

## Kiosk screen

`http://<server>:8080/kiosk.html` is a full-screen page for a monitor beside the station, such as a Raspberry Pi with a small display. After each scan it shows the roll, what is left on it and where it goes in large type, with buttons for the roll's state, **Take to the printer**, **Dried today** and **Archive**. While a print is running the idle screen also shows its name, progress, time left and a picture from the printer's camera taken every few seconds, with a warning when a loaded roll will not last it or a filament unit is damp. Between scans it shows what is waiting to be scanned, in the printer, due for ordering and due for drying.

`kiosk-image/build.sh http://<server>:8080/kiosk.html` builds an SD card image for a Raspberry Pi 4 that boots straight into that page: Raspberry Pi OS Lite with no desktop, and Chromium full-screen under `cage`. It needs Linux with sudo and Docker (used to run the ARM setup under emulation). Write the resulting `.img.xz` to a card of 8 GB or more. The card's `bootfs` partition holds a `kiosk.txt` for the page address, Wi-Fi, screen rotation, time zone, an SSH key and how long the screen stays lit; it is applied at every boot. With the official touch display the backlight goes off after 10 minutes without a touch (`screen_off`, in minutes; 0 keeps it on) and the next touch wakes it without pressing anything on the page; so does scanning a spool at the station. The mouse pointer is hidden unless `pointer=1`. The `kiosk` user has no password, so remote login works only with that key.

The three buttons along the top set the station's mode (normal, receiving a shipment, taking out) from the screen. That mode applies whenever the station's own knob is on normal, and falls back to normal after 15 minutes without a scan.

On a Raspberry Pi running Raspberry Pi OS with the desktop, start it full screen with:

```sh
chromium --kiosk --noerrdialogs --disable-infobars http://<server>:8080/kiosk.html
```

(the command is `chromium-browser` on older releases). To have it come up at boot, add that line to the desktop's autostart file; which file that is depends on the release, so check the Raspberry Pi documentation for yours. The page needs nothing from the Pi but a browser, and the ESP32 station can take its power from one of the Pi's USB ports.

## Station API

```
POST /api/station/scan
Authorization: Bearer <STATION_TOKEN>        (only if the server has one)

{"blocks": "<hex of tag blocks 0-19>", "weight_g": 1249.5}
```

For a plain NFC sticker, send `"uid"` with the sticker's number in hex in place of `"blocks"`. `weight_g` is optional. `state_id` sets the roll's state, and `"amend": true` marks a re-send of the same placement so no second weighing is logged; `"mode"` is `"receive"` while the station is receiving a shipment and `"checkout"` while rolls are being taken out; `"archive": true` retires the roll if it is empty; the response lists the `states` on offer. The response holds the spool, its `location` string and a `loc` object (`rack`, `side`, `row`, `slot`) for the display. The tag format follows the [Bambu-Research-Group RFID-Tag-Guide](https://github.com/Bambu-Research-Group/RFID-Tag-Guide).

```
POST /api/station/weight

{"weight_g": 1249.5}
```

The station sends what is on its scale whenever the reading changes by a gram, and every two seconds besides. The answer carries `"zero": true` once after the kiosk's Zero button was pressed (`POST /api/station/zero`), and the station then zeroes its scale. The kiosk page shows it in its top bar; the server forgets it 15 seconds after the last report. The station's own screen shows the same reading: large when idle, and in the corner of a scan result.

## Tests

```sh
go test ./...
```
