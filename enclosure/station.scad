// Filament station enclosure.
//
// Four printed parts:
//   base      tray holding the load cell, tag reader, ESP32 and HX711
//   platform  round plate the spool lies on, bolted to the load cell's free end
//   spacer    block between the load cell and the platform
//   cover     sloped lid over the front bay, holding the display and the knob
//
// The spool lies flat on the platform, centred by the hub boss. The reader sits
// under the platform, fixed to the base so it does not load the scale. Turn
// the spool until its tag passes over the ring mark on the platform.
//
// Origin: platform centre, z = 0 at the underside of the base. Front is -y.
// Every dimension below is a parameter; the part sizes are typical values for
// generic modules, so MEASURE YOUR OWN PARTS before printing.

part = "assembly"; // "assembly", "base", "platform", "spacer", "cover"

/* [Shell] */
wall = 2.4;
floor_t = 3;
corner_r = 6;
zone = 170;        // outer width, and depth of the part under the platform
exp_board = true;  // the ESP32 sits on its 83 mm square expansion board, in the
                   // front bay; false: bare dev board in a cradle under the platform
bay_d = exp_board ? 120 : 70; // outer depth of the front bay under the cover
bay_wall_h = 10;   // height of the base walls around the front bay
fit = 0.25;        // clearance between mating printed parts

/* [Bar load cell, 5 kg type] */
lc_len = 80;
lc_w = 12.7;
lc_h = 12.7;
lc_hole_inset = 5;   // end of bar to first hole
lc_hole_pitch = 15;  // between the two holes at each end
lc_mount_len = 25;   // length of bar clamped at each end
lc_bolt_d = 5.5;     // base end: clearance for M5
lc_head_d = 10.5;    // base end: clearance for an M5 socket head
lc_plat_bolt_d = 4.5; // platform end: clearance for M4
lc_plat_head_d = 9;   // platform end: an M4 countersunk head
lc_head_h = 5.5;     // counterbore depth in the base
pillar_h = 10;       // lifts the bar off the floor; sets the room for the ESP32
spacer_h = 4;

/* [Platform] */
plat_d = 160;
plate_t = 5;
hub_d = 52;        // centring boss for the spool's hub hole; 0 for none
hub_h = 8;

/* [Tag reader: PN532 module] */
tag_radius = 40;   // spool centre to tag centre. MEASURE THIS on a spool.
reader_w = 42.7;   // along x
reader_d = 40.4;   // along y
reader_t = 1.8;    // pocket depth (board thickness)
reader_gap = 4;    // board top to platform underside; clears the screw heads
reader_ledge = 2;  // lip the board rests on
reader_slot = 16;  // opening for the header and wires, on the +x side
// The board's two 3 mm mounting holes, measured from the board's centre, seen
// from above with the parts side up and the 4-pin I2C header on the right
// (+x). They sit in opposite corners, 25.2 x 27.8 mm apart. [] for none.
reader_holes = [[13.9, -12.6], [-13.9, 12.6]];
reader_hole_d = 2.9; // an M3 screw cuts its own thread in this
reader_post_d = 7;

/* [ESP32-S3 dev board] */
esp_w = 25.5;
esp_l = 69;
esp_x = 62;        // board centre line; USB end sits against the back wall
usb_w = 24;        // back wall opening, wide enough for two ports
usb_h = 9;
usb_z = 11.5;      // floor to port centre, with the board standing on its pins
cradle_h = 6;

/* [ESP32-S3 expansion board: 44-pin "1 into 2" breakout with DC jack] */
// The board is too large to sit under the platform, so the front bay is made
// deep and tall enough to hold it on the right, under the cover, with the
// ESP32's USB ports facing an opening in the right side. It screws to four
// posts with M3 screws.
exp_w = 83;         // board, along x
exp_d = 83;         // board, along y
exp_pitch_x = 76.2; // mounting holes, centre to centre. MEASURE YOUR BOARD:
exp_pitch_y = 76.2; // sellers list 76 to 76.5 mm
exp_hole_d = 2.9;   // an M3 screw cuts its own thread in this
exp_post_d = 7.5;
exp_post_h = 5;     // room under the board for its solder joints
exp_clear = 3;      // gap between the board and the bay walls
exp_port_w = 60;    // opening in the right side for the USB and power leads
exp_port_z = 28;    // top of that opening

/* [HX711 board] */
hx_w = 34;
hx_d = 21;
// Its two mounting holes are at the end with the four output pins (GND, DT,
// SCK, VCC), measured from a seller's photograph scaled to the board's size.
// The board goes in with its parts up and that end towards the ESP32.
hx_hole_end = 5.0;    // hole centres from the output end
hx_hole_back = 3.2;   // the back hole's centre from the back long edge
hx_hole_pitch = 15.5; // between the two holes
hx_hole_d = 1.9;      // an M2 screw cuts its own thread in this
hx_post_d = 4.5;
hx_post_h = 3;        // room under the board for its solder joints
// With the expansion board in the front bay the amplifier sits there too, at
// the back left, beside a second wire pass that lets the load cell's leads in.
hx_x = exp_board ? -28 : -58;
hx_y = exp_board ? -zone / 2 - wall - 3 - 1.6 - (hx_d + 0.6) / 2 : 60;

/* [Cover and display: 2" ST7789 module, landscape] */
cover_t = 2;
cover_front_z = exp_board ? 38 : 14; // top of the cover at its front edge
cover_peak_z = exp_board ? 56 : 0;   // top of the slope; 0: level with the flat strip
cover_flat = exp_board ? 20 : 16;    // flat strip at the back, under the spool's overhang.
                                     // Behind the peak the cover falls to it at 45 degrees.
lip_t = 1.6;
lip_h = 4;
// The cover snaps on: ridges on its rails click into grooves in the base's
// side walls. snap_in is how far a ridge reaches into its groove; raise it
// for a firmer hold, lower it if the cover is too hard to press on.
snap_in = 0.45;
snap_len = 10;      // length of each ridge
snap_hh = 1.2;      // half its height
disp_x = exp_board ? -45 : -22; // display centre across the cover
disp_dy = exp_board ? 14 : 0;   // and up the slope from its middle
// GMT020-02 board: 37 x 62 mm, panel 35.7 x 51.2 mm, visible area 30.6 x 40.8 mm.
disp_pcb_w = 62;
disp_pcb_h = 37;
disp_header_side = -1; // -1: header pins on the short edge away from the knob, 1: towards it
disp_win_w = 43.8;   // visible area plus 1.5 mm all round
disp_win_h = 33.6;
// The visible area sits 3.2 mm towards the header from the middle of the holes.
disp_win_dx = 3.2 * disp_header_side;
disp_win_dy = 0;
// The board screws to four standoffs behind the window with M2 x 3 screws.
disp_hole_px = 58;   // mounting holes, centre to centre along the board
disp_hole_py = 28;   // and across it
disp_hole_d = 1.9;   // an M2 screw cuts its own thread in this
disp_post_d = 5;
disp_post_h = 3.5;   // board face to the inside of the cover: the 2.2 mm panel, its tape and some air
knob_d = 7.2;        // hole for the rotary encoder's threaded bushing (EC11); 0 for none
knob_x = exp_board ? -45 : 48; // with the board in the bay the knob sits in front of the display
knob_dy = exp_board ? -25 : 0;
notch_x = 55;        // wire pass between the bays, on the right
notch_w = 16;
notch2_x = exp_board ? -55 : 0; // second wire pass, on the left, for the load cell; 0 for none

$fn = 64;

// ---- derived ----
depth = zone + bay_d;
yc = -bay_d / 2;                       // centre of the whole base in y
yf = -zone / 2 - bay_d;                // front face
y_div = -zone / 2;                     // centre line of the divider wall
yb = y_div - wall / 2 - fit;           // back face of the cover
z_bar0 = floor_t + pillar_h;
z_bar1 = z_bar0 + lc_h;
z_plate0 = z_bar1 + spacer_h;
z_wall = z_plate0 - 2;                 // base walls stop short of the platform
cover_back_z = z_plate0;
reader_x = 0;
reader_y = -tag_radius;
z_reader = z_plate0 - reader_gap;
r_in = max(corner_r - wall, 0.5);
exp_x = zone / 2 - wall - exp_clear - exp_w / 2;   // board centre: against the right wall
exp_y = yf + wall + exp_clear + exp_d / 2;         // and the front wall
slope_top_z = cover_peak_z > 0 ? cover_peak_z : cover_back_z;
bay_in_d = bay_d - 1.5 * wall;
bay_in_yc = (yf + wall + y_div - wall / 2) / 2;
step_run = slope_top_z - cover_back_z;            // the 45 degree fall behind the peak
slope_y1 = yb - cover_flat - step_run;
slope_a = atan2(slope_top_z - cover_front_z, slope_y1 - yf);
slope_ym = (yf + slope_y1) / 2;
slope_zm = (cover_front_z + slope_top_z) / 2;

echo(str("At the height of the spool's underside the cover is ", -100 - (slope_y1 + slope_top_z - (z_plate0 + plate_t)), " mm clear of a 200 mm spool"));
echo(str("Base footprint: ", zone, " x ", depth, " mm, platform top at z = ", z_plate0 + plate_t));

module rr2(w, d, r) { offset(r) square([w - 2 * r, d - 2 * r], center = true); }
module rrect(w, d, r, h) { linear_extrude(h) rr2(w, d, r); }
module lc_holes_at(x_end, dir) {
  for (dx = [lc_hole_inset, lc_hole_inset + lc_hole_pitch]) translate([x_end + dir * dx, 0, 0]) children();
}

// ---------------- base ----------------
module reader_pedestal() {
  rw = reader_w + 0.4; rd = reader_d + 0.4; rim = 1.8;
  // posts under the board's mounting holes
  difference() {
    intersection() {
      for (h = reader_holes) translate([reader_x + h[0], reader_y + h[1], 0]) cylinder(d = reader_post_d, h = z_reader - reader_t);
      translate([reader_x - rw / 2 - rim, reader_y - rd / 2 - rim, 0]) cube([rw + 2 * rim, rd + 2 * rim, z_reader]);
    }
    for (h = reader_holes) translate([reader_x + h[0], reader_y + h[1], z_reader - reader_t - 10]) cylinder(d = reader_hole_d, h = 11);
  }
  difference() {
    translate([reader_x - rw / 2 - rim, reader_y - rd / 2 - rim, 0]) cube([rw + 2 * rim, rd + 2 * rim, z_reader]);
    translate([reader_x - rw / 2, reader_y - rd / 2, z_reader - reader_t]) cube([rw, rd, reader_t + 1]);
    translate([reader_x - rw / 2 + reader_ledge, reader_y - rd / 2 + reader_ledge, floor_t])
      cube([rw - 2 * reader_ledge, rd - 2 * reader_ledge, 100]);
    translate([reader_x, reader_y - reader_slot / 2, floor_t]) cube([rw, reader_slot, 100]);
  }
}

module exp_holes() {
  for (sx = [-1, 1], sy = [-1, 1]) translate([exp_x + sx * exp_pitch_x / 2, exp_y + sy * exp_pitch_y / 2, 0]) children();
}
// Where the amplifier's two holes are, with the output end towards +x.
module hx_holes() {
  for (dy = [0, hx_hole_pitch]) translate([hx_x + hx_w / 2 - hx_hole_end, hx_y + hx_d / 2 - hx_hole_back - dy, 0]) children();
}
// Two posts under the holes, and a ledge under the board's other end so that
// it sits level.
module hx_posts() {
  hx_holes() cylinder(d = hx_post_d, h = floor_t + hx_post_h);
  translate([hx_x - hx_w / 2 - 0.3, hx_y - hx_d / 2 - 0.3, 0]) cube([1.5, hx_d + 0.6, floor_t + hx_post_h]);
}

module exp_posts() { exp_holes() cylinder(d = exp_post_d, h = floor_t + exp_post_h); }

module cradle(x0, y0, w, d, open_back = false) {
  ct = 1.6;
  difference() {
    translate([x0 - ct, y0 - ct, 0]) cube([w + 2 * ct, d + (open_back ? ct : 2 * ct), floor_t + cradle_h]);
    translate([x0, y0, floor_t]) cube([w, d + (open_back ? 1 : 0), 100]);
  }
}

module base() {
  esp_y1 = zone / 2 - wall;
  difference() {
    union() {
      difference() {
        translate([0, yc, 0]) rrect(zone, depth, corner_r, z_wall);
        translate([0, yc, floor_t]) rrect(zone - 2 * wall, depth - 2 * wall, r_in, z_wall);
      }
      if (exp_board) exp_posts();
      translate([-zone / 2 + wall / 2, y_div - wall / 2, 0]) cube([zone - wall, wall, z_wall]); // divider
      translate([-lc_len / 2, -lc_w / 2 - 2, 0]) cube([lc_mount_len, lc_w + 4, z_bar0]);      // load cell pillar
      reader_pedestal();
      if (!exp_board) cradle(esp_x - esp_w / 2 - 0.5, esp_y1 - esp_l - 0.5, esp_w + 1, esp_l + 0.5, open_back = true);
      cradle(hx_x - hx_w / 2 - 0.3, hx_y - hx_d / 2 - 0.3, hx_w + 0.6, hx_d + 0.6);
      hx_posts();
    }
    // grooves the cover's ridges click into
    snaps(zone / 2 - wall, snap_len + 1, snap_hh + 0.3, snap_in + 0.2);
    // front bay walls are low; the cover stands on them
    translate([-zone, yf - 1, bay_wall_h]) cube([2 * zone, bay_d - wall / 2 + 1, 100]);
    // wire passes through the divider
    for (nx = notch2_x != 0 ? [notch_x, notch2_x] : [notch_x])
      translate([nx - notch_w / 2, y_div - wall, floor_t + 4]) cube([notch_w, 2 * wall, 100]);
    // load cell bolts, from underneath
    lc_holes_at(-lc_len / 2, 1) translate([0, 0, -1]) {
      cylinder(d = lc_bolt_d, h = z_bar0 + 2);
      cylinder(d = lc_head_d, h = lc_head_h + 1);
    }
    // screw holes in the amplifier's posts, stopping short of the underside
    hx_holes() translate([0, 0, 1.2]) cylinder(d = hx_hole_d, h = 100);
    if (exp_board) {
      // screw holes in the posts, stopping short of the underside
      exp_holes() translate([0, 0, 1]) cylinder(d = exp_hole_d, h = 100);
    } else {
      // USB opening in the back wall
      translate([esp_x - usb_w / 2, esp_y1 - 1, floor_t + usb_z - usb_h / 2]) cube([usb_w, wall + 2, usb_h]);
    }
  }
}

// ---------------- platform and spacer ----------------
module platform() {
  cs_h = (lc_plat_head_d - lc_plat_bolt_d) / 2; // 90 degree countersink
  difference() {
    union() {
      cylinder(d = plat_d, h = plate_t);
      if (hub_d > 0) translate([0, 0, plate_t]) cylinder(d1 = hub_d, d2 = hub_d - 3, h = hub_h);
    }
    if (hub_d > 0) translate([0, 0, plate_t]) cylinder(d = hub_d - 9, h = hub_h + 1);
    lc_holes_at(lc_len / 2, -1) {
      translate([0, 0, -1]) cylinder(d = lc_plat_bolt_d, h = plate_t + 2);
      translate([0, 0, plate_t - cs_h]) cylinder(d1 = lc_plat_bolt_d, d2 = lc_plat_head_d, h = cs_h + 0.01);
      translate([0, 0, plate_t]) cylinder(d = lc_plat_head_d, h = hub_h + 1);
    }
    // ring groove marking where the tag has to sit
    translate([reader_x, reader_y, plate_t - 0.4]) difference() {
      cylinder(d = 32, h = 1);
      translate([0, 0, -1]) cylinder(d = 29.6, h = 3);
    }
  }
}

module spacer() {
  difference() {
    translate([lc_len / 2 - lc_mount_len, -lc_w / 2 - 2, 0]) cube([lc_mount_len, lc_w + 4, spacer_h]);
    lc_holes_at(lc_len / 2, -1) translate([0, 0, -1]) cylinder(d = lc_plat_bolt_d, h = spacer_h + 2);
  }
}

// ---------------- cover ----------------
// Side profile in (y, z); ext pushes the open bottom edge further down.
// Side profile in (y, z). The cover is made to print standing on its front
// face without supports: behind the peak it falls at 45 degrees, and it has no
// back wall, since the base's divider closes it there.
// Where the snaps are: [side (-1 left, 1 right), y]. The right side has only
// the rear one when the slot for the USB leads takes up the rest of it.
snap_zc = bay_wall_h - 2.2;
snap_at = concat([[-1, yb - 10], [-1, yf + 35], [1, yb - 10]], exp_board ? [] : [[1, yf + 35]]);
// A ridge or groove on the plane x = 0 pointing along +x: a low roof shape
// whose ends taper, so that it prints without support either way up.
module snap_shape(len, hh, reach) {
  hull() {
    translate([-0.2, -len / 2, -hh]) cube([0.2, len, 2 * hh]);
    translate([reach - 0.01, -(len / 2 - reach), -0.05]) cube([0.01, len - 2 * reach, 0.1]);
  }
}
module snaps(x, len, hh, reach) {
  for (s = snap_at) translate([s[0] * x, s[1], snap_zc]) mirror([s[0] < 0 ? 1 : 0, 0, 0]) snap_shape(len, hh, reach);
}

module cover_profile(ext = 0, back = 0) {
  polygon([[yf, bay_wall_h - ext], [yf, cover_front_z], [slope_y1, slope_top_z],
           [slope_y1 + step_run, cover_back_z], [yb + back, cover_back_z], [yb + back, bay_wall_h - ext]]);
}
module cover_outer() {
  intersection() {
    translate([-zone / 2, 0, 0]) rotate([90, 0, 90]) linear_extrude(zone) cover_profile();
    translate([0, yc, 0]) rrect(zone, depth, corner_r, 200);
  }
}
module cover_cavity() {
  intersection() {
    translate([-zone / 2 + cover_t, 0, 0]) rotate([90, 0, 90]) linear_extrude(zone - 2 * cover_t)
      offset(delta = -cover_t) cover_profile(ext = 10, back = 10);
    translate([0, yc, -50]) rrect(zone - 2 * cover_t, depth - 2 * cover_t, max(corner_r - cover_t, 0.5), 300);
  }
}
module on_slope(x, dy = 0) { translate([x, slope_ym, slope_zm]) rotate([slope_a, 0, 0]) translate([0, dy, 0]) children(); }

module disp_holes() {
  for (sx = [-1, 1], sy = [-1, 1]) on_slope(disp_x, disp_dy) translate([sx * disp_hole_px / 2, sy * disp_hole_py / 2, 0]) children();
}

module cover() {
  rail_x = zone / 2 - wall - fit;      // outer face of the rails
  rail_y0 = yf + wall + r_in + fit;    // their front ends, just behind the base's rounded inside corners
  z_lip = bay_wall_h - lip_h;
  difference() {
    union() {
      difference() { cover_outer(); cover_cavity(); }
      // a rail down each side drops inside the base walls; its back end
      // meets the divider, and the snaps hold the cover front to back
      difference() {
        intersection() {
          for (sx = [-1, 1]) translate([sx > 0 ? rail_x - lip_t : -zone / 2, rail_y0, z_lip])
            cube([zone / 2 - rail_x + lip_t, yb - rail_y0, lip_h + 3]);
          union() {
            cover_outer();
            for (sx = [-1, 1]) translate([sx > 0 ? rail_x - lip_t : -rail_x, rail_y0, z_lip]) cube([lip_t, yb - rail_y0, lip_h + 0.01]);
          }
        }
        // front ends cut back at 45 degrees so they print without support
        translate([-zone, 0, 0]) rotate([90, 0, 90]) linear_extrude(2 * zone)
          polygon([[rail_y0 - 1, bay_wall_h], [rail_y0 - 1, z_lip - 1], [rail_y0 + lip_h + 1, z_lip - 1], [rail_y0, bay_wall_h]]);
      }
      // ridges that click into the base's walls
      snaps(rail_x, snap_len, snap_hh, fit + snap_in);
      // standoffs the display board screws to
      intersection() {
        disp_holes() translate([0, 0, -cover_t - disp_post_h]) cylinder(d = disp_post_d, h = disp_post_h + 0.5);
        cover_outer();
      }
    }
    // screw holes, stopping short of the outside face
    disp_holes() translate([0, 0, -cover_t - disp_post_h - 1]) cylinder(d = disp_hole_d, h = disp_post_h + cover_t);
    on_slope(disp_x, disp_dy) translate([disp_win_dx, disp_win_dy, 0]) cube([disp_win_w, disp_win_h, 4 * cover_t], center = true);
    if (knob_d > 0) on_slope(knob_x, knob_dy) cylinder(d = knob_d, h = 30, center = true);
    // open-bottomed slot in the right side for the USB and power leads; its
    // back end slopes at 45 degrees, again to print without support
    if (exp_board) translate([zone / 2 - 12, 0, 0]) rotate([90, 0, 90]) linear_extrude(13)
      polygon([[exp_y - exp_port_w / 2, -1], [exp_y - exp_port_w / 2, exp_port_z],
               [exp_y + exp_port_w / 2, exp_port_z], [exp_y + exp_port_w / 2 + exp_port_z + 1, -1]]);
  }
}

// ---------------- output ----------------
if (part == "base") base();
else if (part == "platform") platform();
else if (part == "spacer") spacer();
else if (part == "cover") translate([0, 0, -yf]) rotate([90, 0, 0]) cover(); // as printed: on its front face
else if (part == "overlap") intersection() { base(); cover(); } // a check: only the snap ridges should show
else {
  color("silver") base();
  color("dimgray") translate([-lc_len / 2, -lc_w / 2, z_bar0]) cube([lc_len, lc_w, lc_h]); // load cell
  color("orange") translate([0, 0, z_bar1]) spacer();
  color("white", 0.85) translate([0, 0, z_plate0]) platform();
  color("silver") cover();
  if (exp_board) color("green", 0.6) translate([exp_x - exp_w / 2, exp_y - exp_d / 2, floor_t + exp_post_h]) cube([exp_w, exp_d, 1.6]);
  // spool outline, 200 mm across and 67 mm wide
  %translate([0, 0, z_plate0 + plate_t]) difference() {
    cylinder(d = 200, h = 67);
    translate([0, 0, -1]) cylinder(d = 55, h = 69);
  }
}
