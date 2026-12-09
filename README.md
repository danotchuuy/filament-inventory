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
3. On **Find filament**, pick the filament and enter the grams from the slicer.

Simulated scans take the same code path as real ones.

## How it works

- **Identity.** Both tags on a spool carry the same tray UID, which is the spool's key. Either side can be scanned.
- **Remaining filament.** The tag does not record usage, so remaining = scale reading − empty carrier weight. The defaults (250 g spool, 35 g refill core) are estimates: weigh your own empties and set them under **Settings**. One spool can have its own empty weight in its detail view.
- **Placement.** A rack holds spools, refills, or both. A spool seen for the first time gets the first free slot in a rack that takes its kind, in the order racks were added; what a rack holds can be changed later on the Racks page. It keeps that slot while it is out being printed, so scanning it again sends it back to the same place. Archiving a used-up spool frees the slot.
- **Scan without weight.** If the platform reads under 30 g the scan only looks the spool up. Hold a tag to the reader to ask "where does this go?".
- **Refills.** The tag does not say whether a roll is a bare refill. A first scan weighing about nominal + refill core is taken to be a refill; anything else a spool. A part-used spool with roughly 785–885 g left lands in the same window, so check the type on the display and correct it in the spool's detail view if needed. When you load a refill onto a spool, press **Loaded onto a spool** there: it moves to a spool slot and switches to the spool's empty weight.
- **Do I have enough.** Spools are matched on filament type and tag colour. The emptiest spool that still covers the job is offered first so part-used spools get finished. If no loaded spool is enough it says whether a refill is, or whether only the combined stock is.

- **Check a model.** Paste a MakerWorld model link on **Check a Model**. The server reads the model's print profiles, adds up the grams of each filament across the selected ones, and matches each against stock of the same material by colour nearness (the designer's slicer colours are rarely an exact Bambu colour, so check the swatches). Whatever is missing or short goes into a list to order. If the linked profile is one part of a set ("1/2 …", "2/2 …"), the other parts for the same printer are selected with it. When the model has a ready-to-build kit, its filament list names the exact store filaments (for example "PLA Matte, Matte Terracotta (11203)", code `A01-R2`). That code is the variant id on a spool's tag, so stock is matched by code first, with near colours offered as substitutes, and the order list uses the real names with store links. The kit gives no amounts, so each kit filament is tied to a sliced colour to get its grams: by tag colour when you own one, otherwise by the colour words in its name. Rolls on the Purchases page that are bought but not scanned in yet count as well: a kit filament with the same code already on order is shown as "On order" and left off the list to buy. This uses the JSON endpoint MakerWorld's own pages call, which is not a documented API and may change or start refusing requests.

- **Purchases and cost.** On **Purchases**, upload a Bambu Lab invoice PDF (or paste invoice text, or type the lines in). The server reads the filament lines for you to check, then saves them as an order. Rolls you have bought but not scanned yet sit in a "waiting to be scanned" list. When a new spool is scanned, the oldest waiting roll with the same tag code (the start of the store SKU, like `A00-K0`) comes off the list and the spool takes its cost; if the invoice says "Refill", that also settles the spool-or-refill question. Each spool then shows what it cost and the value of the filament left on it. The uploaded PDF is kept in the data volume and linked from its order. A roll's cost is what was paid for it: the line's subtotal after discount plus its tax, divided by the quantity. Lines that are not filament (kits, empty spools) are left out and listed, and a warning appears if the lines do not add up to the invoice total. The reader is tested against one real Bambu Lab US invoice; check the lines it finds, especially for other regions.

Colour names are a rough guess from the tag's RGB value (the tag has no name). Edit them in the detail view.

## Build the station

> The firmware has not been compiled or run on hardware yet. Expect to fix small things on first build.

### Parts

| Part | Notes |
| --- | --- |
| ESP32-S3-DevKitC-1 | Any ESP32 works if you change the pins in `config.h` |
| PN532 NFC module | Set its mode switches to I2C |
| HX711 amplifier + 5 kg bar load cell | 1 g resolution is plenty |
| 2" ST7789 SPI display, 240×320 | |

### Wiring

| Signal | ESP32-S3 pin |
| --- | --- |
| PN532 SDA / SCL | 8 / 9 |
| PN532 IRQ / RSTO (reset) | 6 / 7 |
| HX711 DOUT / SCK | 4 / 5 |
| Display SCL (clock) / SDA (data) | 12 / 11 |
| Display CS / DC / RST / BL | 10 / 13 / 14 / 21 |
| Push button (other leg to GND) | 15 |

Power everything from 3V3 and GND. All pins are set in `firmware/include/config.h`.

The tags sit inside the spool's side walls near the hub. Mount the PN532 flat under the weighing platform, off-centre, so a spool laid on its side puts a tag within about 3 cm of it. Fix the reader to the base, not the platform, so its cable does not pull on the load cell. Keep metal away from the antenna.

### Enclosure

`enclosure/station.scad` is a parametric OpenSCAD design with four parts: a base tray, a round weighing platform, a spacer for the load cell, and a sloped front cover holding the display and a 12 mm panel push button. Set `part` at the top of the file to export each one. The base is 170 × 240 mm.

![Assembly with a spool outline](enclosure/assembly.png)

> The parts render as valid solids but have not been printed or test-fitted, and the sizes are typical values for generic modules. Measure your boards and edit the parameters before printing.

Ready-made STLs for the default parameters are in `enclosure/stl/`. To regenerate one after editing: `openscad -D 'part="base"' -o base.stl station.scad`. The platform and spacer print flat without supports; the cover needs supports.

The number that matters most is `tag_radius`: the distance from the spool's centre to its tag. Find it with the reader wired up on the bench before printing the base. In use, the spool lies flat on the platform over the hub boss and you turn it until the tag passes over the ring mark.

You also need four screws for the load cell (usually M4 at one end and M5 at the other): socket heads from under the base, countersunk ones through the platform.

### Flash

```sh
cd firmware
cp include/config.example.h include/config.h   # then set WiFi and SERVER_URL
pio run -t upload
```

Needs [PlatformIO](https://platformio.org/install/cli).

### Calibrate the scale

Hold the button for 2 seconds, clear the platform when asked, then place a known weight (1000 g unless you change `CAL_WEIGHT_G`). The factor is saved on the device. A short press zeroes the scale.

## Station API

```
POST /api/station/scan
Authorization: Bearer <STATION_TOKEN>        (only if the server has one)

{"blocks": "<hex of tag blocks 0-19>", "weight_g": 1249.5}
```

`weight_g` is optional. The response holds the spool, its `location` string and a `loc` object (`rack`, `side`, `row`, `slot`) for the display. The tag format follows the [Bambu-Research-Group RFID-Tag-Guide](https://github.com/Bambu-Research-Group/RFID-Tag-Guide).

## Tests

```sh
go test ./...
```
