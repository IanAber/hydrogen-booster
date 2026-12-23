# Hydrogen Booster Control

A Go control program for a two-stage hydraulic hydrogen booster (Stage 1 =
cylinders A/B, Stage 2 = cylinders C/D, each driven by its own hydraulic
ram), with a built-in web front end. Everything runs from a single binary
— the web UI is compiled into it via `go:embed`, no external files or
internet access needed at runtime.

## Running it

```
go run .
```

Then open `http://localhost:8080`. By default the program drives a
**simulated** hydraulic/hydrogen circuit (`SimulatedIO` in `io.go`) so you
can exercise the whole sequence — including the 700 bar vent cycle — with
no hardware attached.

## Version number

The version (`MAJOR.MINOR.PATCH`) lives in the `VERSION` file, is
compiled into the binary, and shows in the footer of every page and in
the journal at startup. A git pre-commit hook bumps `PATCH` on every
commit. Turn the hook on once per clone:

```
git config core.hooksPath .githooks
```

Change `MAJOR`/`MINOR` by editing `VERSION` by hand. The next commit
then bumps `PATCH` from whatever you set, so set `PATCH` one below the
number you want.

## GPIO chips

The relay expander, digital inputs and LED outputs each name their GPIO
chip by its kernel **label** - `mcp23017` for the relay expander,
`pinctrl-rp1` for the CM5's own GPIO - not by `/dev/gpiochipN`, because
those numbers changed between kernel versions. The admin screen lists the
chips found on the board under each chip field. A value starting with `/`
is still taken as a device path. A config saved by an older build with
the old default paths (`/dev/gpiochip16`, `/dev/gpiochip0`) is switched
to the labels when it loads. If a chip can't be found, the journal line
lists every chip on the board with its label.

## How the control logic maps to your description

- **`stage.go`** implements one reciprocating hydraulic ram (used once for
  Stage 1/A-B, once for Stage 2/C-D). Each stroke ends, and the direction
  valve (`1A`/`2A`) reverses, when **either**:
  - hydraulic pressure spikes (rises by a configurable amount within a
    short window) — the signature of the ram stalling against the gas
    column at the end of a stroke, or
  - a configurable max stroke time elapses first (a safety/fallback
    timeout, e.g. if a spike is missed).

  On every reversal, the secondary valve (`1B`/`2B`) is energised for
  ~500 ms **coincident with** the direction change, exactly as specified,
  then de-energised again (`Stage.pulseSecondary`).

- **Synchronisation** (`controller.go`, `Controller.stage2.AllowReverse`):
  Stage 2 is downstream of Stage 1 (it receives Stage 1's output), so it's
  held (direction valve left as-is) if it would get more than
  `Safety.MaxSyncStrokeLead` strokes ahead of Stage 1, and released again
  as soon as Stage 1 catches up. Tune `MaxSyncStrokeLead` and the per-stage
  stroke-time/spike settings to match the real machine's timing.

- **Job sequencing** (`Controller.Start` / `superviseJob` / `tickVent`):
  operator sets a target output pressure, a target mass (kg), and picks a
  350 or 700 bar output (on a 350 bar only system, 350 is assumed; with
  the 700 bar option the customer screen requires a choice for every
  delivery). Start opens the Hydrogen Input solenoid (`H2Input`) and the
  chosen output solenoid (`H2Output350` or `H2Output700`). Both stages run
  until *either* target is reached, then stop and all three hydrogen
  solenoids close (as they also do on an operator stop or fault). On a
  system with the 700 bar option the 700 bar vent then runs, followed
  later by the final vent - see [Venting cycle](#venting-cycle-700-bar-systems).

- **Status LEDs** (`ledmodule.go`, `Controller.tickLeds`): four indicator
  LEDs on the board's digital output connectors (Output 0-7 = GPIO17, 19,
  20, 21, 22, 23, 24, 26 on the CM5's own GPIO, chip `pinctrl-rp1`). H2 Inlet Active, 350Bar Active and
  700Bar Active follow their solenoids; Vent Active is lit through the
  post-fill vent and flashes at 1 Hz through the final vent. Each LED's output is picked on the admin screen, and a save
  that puts two LEDs on the same output is refused.

- **Safety interlocks** (`Controller.superviseSafety`): both hydraulic
  circuits' pressure, the hydrogen output pressure, and all temperature
  sensors are checked against configurable limits every poll cycle; a
  breach stops both stages, closes the vent valve, and latches a fault
  that the operator must acknowledge (`Clear Fault` button / `/api/clearfault`)
  before starting another job.

- **Pump motor over current** (`Motor1OverCurrent`/`Motor2OverCurrent`
  digital inputs): a dry contact from each hydraulic pump motor's
  overload. A trip emergency-stops the booster and latches a lockout
  (`motorOverCurrentLockout` in `/api/status`): the customer screen
  disables Start and the operator screen says to check the motor before
  clearing the fault. Start is also refused while a contact is still
  tripped. The board has fewer inputs than signals, so by default both
  contacts share Input-8 (wired in series) and a trip faults both
  motors; give each its own connector on the admin screen once one is
  free. Only these two signals may share a connector.

- **Digital input polarity**: every digital input row on the admin
  screen has a Polarity - Normal (a high input is the active state: oil
  low, motor stopped, hydrogen detected, nozzle lifted, over current) or
  Inverted (a low input is, e.g. a normally-closed contact, so a broken
  wire also reads as the fault). The over-current inputs default to
  Inverted. A config file saved before these inputs existed loads with
  them unassigned; with live digital data on, that stops the booster as
  an unreadable input until they're assigned.

- **Mass estimate** (`gas.go`): there's no flow meter in the sensor list
  you described, so delivered mass is estimated from how much the mass of
  gas *in the storage tank bank* has dropped (pressure + temperature +
  known tank volume, via the ideal gas law with a rough hydrogen
  compressibility correction). **This is an HMI-quality estimate, not a
  custody-transfer or fuelling-protocol grade measurement** — see the
  comment at the top of `gas.go`.

## Venting cycle (700 bar systems)

On a system with the 700 bar option (`Nozzles.Has700Bar`), every
completed fill - through either nozzle - is followed by two separate
vents of the delivery line through `VentValve`:

1. the **post-fill vent**, straight away, with every hydrogen valve shut;
2. the **final vent**, after the screens have been left alone for a
   while, which reopens the output valves and depressurises the line
   again.

A 350 bar only system has neither: the fill goes straight to Complete.

All pressures below are the hydrogen **output pressure**, median-filtered
(`OutputPressureFilterSamples`) to reject the check valve's spikes. All
defaults can be changed on the admin screen (Tank & Vent) or in the
config file.

### Post-fill vent (`Controller.tickVent`, phase `venting`)

When either fill target is reached the stages and pumps stop and
`H2Input`, `H2Output350` and `H2Output700` all close. The vent then
steps down on output pressure:

| Stage | Starts when output pressure is | Vent | Default |
|---|---|---|---|
| 1 | (immediately) | pulsed | 35 ms open / 300 ms closed |
| 2 | at or below the **intermediate pressure** | pulsed slower | 200 bar; 60 ms open / 150 ms closed |
| 3 | at or below the **third stage pressure** | held fully open | 100 bar |
| end | at or below the **final pressure** | closed - fill Complete | 0 bar |

- Each stage latches: a reading that bounces back over a threshold
  doesn't return to an earlier stage. A fill that ends below a threshold
  goes straight to the matching stage.
- **Maximum vent time** (default 2 minutes): if the final pressure
  hasn't been reached by then - e.g. a sensor that never reads quite
  zero - the vent closes and the fill completes anyway, with an error
  logged. Without this the skid would sit in `venting` with new fills
  refused.
- When the vent ends (either way) the final vent is armed.

### Final vent (`Controller.tickFinalVent`, phase `depressurising`)

1. **Idle wait** (default 2 minutes). Any tap or key press on the
   customer or operator screen (`POST /api/activity`) restarts it, and
   manual piston control holds it off.
2. **Repressurise** (default 2 s). `H2Output700` opens with `H2Input`
   shut and the vent closed, so the line refills from the last
   cylinder. The final vent always runs, however low the line pressure
   is when the wait ends. No pressure step below is acted on until the
   repressurise time is over, because the line may start near 0 bar.
3. **Pulse** the vent with the stage 1 on/off times (35/300 ms).
4. At or below **350 bar**, `H2Output350` opens too, so both nozzle
   lines vent.
5. At or below the **Main Vent Pressure** (default 50 bar) the vent is
   held fully open.
6. Below the **Idle Pressure** (default 5 bar) the vent and all three
   hydrogen valves close and the phase returns to Complete. A line that
   didn't repressurise above the Idle Pressure is closed up as soon as
   the repressurise time ends.

Steps 4 and 5 latch like the post-fill vent's stages. The final vent runs
once per fill.

### Starting, stopping and faults

- **Start** is refused during both vents. Starting a new fill during the
  idle wait cancels that fill's final vent; the new fill arms its own.
- **Stop** during either vent closes the vent and every hydrogen valve,
  and cancels the final vent.
- A **fault** does the same. If the output pressure becomes unreadable
  mid-vent the valves stay as they are until `superviseSafety` raises
  the sensor fault, which closes them.
- The vent can never be reopened after a Stop or fault: each pulse
  re-checks the phase under the controller lock before switching the
  valve.

### Pulse timing

The vent pulses are far shorter than the 100 ms control loop, so they
are driven by their own goroutine (`Controller.runVentPulses`), switching
the valve to the millisecond. The control loop only decides when pulsing
starts, changes speed and stops. Pulse on/off times are set in **5 ms
steps**, and an on time, or any off time other than 0, must be **at
least 25 ms** - the time the vent solenoid needs to react. An off time of
0 holds the vent open for that stage.

### Indicators

- **Vent Active LED**: lit for the whole post-fill vent, flashing at
  1 Hz throughout the final vent.
- **700Bar / 350Bar Active LEDs**: follow their solenoids, so they light
  as the final vent opens each output.
- The screens show the phases as "Venting" and "Final vent".

### Settings

| Admin screen | Config file key | Default |
|---|---|---|
| Vent pulse on / off time | `vent.onTimeMs` / `vent.offTimeMs` | 35 / 300 ms |
| Vent intermediate pressure (slow pulse) | `vent.slowPressureBar` | 200 bar |
| Vent slow pulse on / off time | `vent.slowOnTimeMs` / `vent.slowOffTimeMs` | 60 / 150 ms |
| Vent third stage pressure (held open) | `vent.openPressureBar` | 100 bar |
| Vent final pressure (vent closes) | `vent.endPressureBar` | 0 bar |
| Vent maximum time | `vent.maxTimeSec` | 120 s |
| Idle period before final vent | `finalVent.idlePeriodSec` | 120 s |
| Final vent repressurise time | `finalVent.repressuriseTimeMs` | 2000 ms |
| Main Vent Pressure | `finalVent.mainVentPressureBar` | 50 bar |
| Idle Pressure | `finalVent.idlePressureBar` | 5 bar |

A save is refused unless intermediate > third stage > final ≥ 0 bar,
Main Vent Pressure > Idle Pressure, and the pulse times follow the rules
above.

## Persisting configuration to a file

Timing and pressure/temperature settings (everything on the admin
screen) can be saved to a human-readable JSON file so they survive a
restart:

```
go run . -config /path/to/config.json
```

`-config` defaults to `config.json` in the working directory. On startup
the program loads that file if it exists (logging `Loaded configuration
from ...`) and merges it onto the built-in defaults (`DefaultConfig()`
in `config.go`, which also still supplies the relay/sensor wiring - see
below); if the file doesn't exist yet, it just logs that it's using
built-in defaults and carries on; on the CM5 board you'd typically run
this from a systemd unit with an absolute `-config` path, e.g.
`/etc/hydrogen-booster/config.json`, so it survives across working
directories/deployments.

The admin screen (`/admin.html`) has two separate actions, deliberately
kept apart:

- **Apply** — takes effect immediately (in memory only). Good for trying
  a setting live without committing to it.
- **Apply & Save to File** — does the same, and also writes the file at
  the `-config` path as indented, human-readable JSON (not compressed/
  minified), so it's still in effect the next time the program starts.

The file is intentionally just the editable settings (`ConfigDTO`) - the
same shape the admin screen edits - so it's easy to read or hand-edit on
the device, e.g.:

```json
{
  "pollPeriodMs": 100,
  "stage1": {
    "name": "Stage 1 (A/B)",
    "minStrokeTimeMs": 300,
    "maxStrokeTimeMs": 6000,
    "spikeDeltaBar": 15,
    "spikeWindowMs": 250,
    "pulseDurationMs": 500
  },
  "...": "stage2, safety, tank, vent follow the same shape"
}
```

## Admin / configuration screen

`http://localhost:8080/admin.html` (linked from the main dashboard) lets an
operator or engineer adjust, on the fly, with no restart:

- Per-stage **min/max stroke time**, **pressure-spike threshold and
  window**, and **pulse valve duration** (Stage 1 and Stage 2 separately)
- **Safety limits**: max hydraulic pressure, max hydrogen pressure, max
  temperature, sensor max age, max synchronisation stroke lead
- **Tank** bank volume/nominal pressure/temperature (used for the mass
  estimate)
- **Venting**: the post-fill vent's pressures, pulse on/off times and
  maximum time, and the final vent's idle period, repressurise time and
  pressures (see [Venting cycle](#venting-cycle-700-bar-systems))
- The control-loop **poll period**

Backed by `GET`/`POST /api/config` (`liveconfig.go`, `configfile.go`,
`webserver.go`), which validate (e.g. max stroke time must exceed min,
limits must be positive) before applying. A change takes effect on the
very next control-loop tick — typically well under the poll period,
~100ms by default. See "Persisting configuration to a file" above for
how Apply vs. Apply & Save to File differ.

## Pressure input module (CAN bus)

The first real sensor driver: a 6-channel 4-20mA loop pressure input
module talking over isolated CAN bus. Protocol (confirmed against the
real hardware):

```
request:  cansend can0 101#020006      (function 0x02, offset 0x00, count 0x06)
response: two 8-byte frames on ID 0x001, each:
            byte0        = echoed function code
            byte1        = channel offset of the first value in this frame
            bytes2-7     = up to three 16-bit raw values, big-endian (high byte first)
```

- **`canframe.go`** — the protocol itself (frame build/parse), pure Go with no hardware dependency, unit-tested against the exact bytes from the real module.
- **`cansocket_linux.go`** — the real driver: a raw Linux SocketCAN (`AF_CAN`/`CAN_RAW`) socket, stdlib only (`syscall`/`net`, no external CAN library or `golang.org/x/sys` dependency to fetch). Expects the interface already up at the configured bitrate (e.g. `ip link set can0 up type can bitrate 500000`, normally a boot-time systemd/netplan unit on the CM5 image, not this program's job).
- **`pressuremodule.go`** — polls the module, applies each channel's calibration, and implements the live/simulation switch described below.
- **`compositeio.go`** — layers the pressure module over the existing simulated IO, so anything not assigned to a CAN channel is still served by `SimulatedIO`, and everything else in the codebase (`Stage`, `Controller`, the web UI) doesn't know or care which sensors are real yet.

### Channel assignment and calibration

Each of the 6 physical channels can be, from the admin screen:
- **Enabled/disabled**
- **Assigned** to one of the five pressure readings the system uses (`Hyd1Pressure`, `Hyd2Pressure`, `TankPressure`, `InterStagePressure`, `OutputPressure`) - assigning the same reading to two enabled channels is rejected
- **Calibrated** with a two-point linear fit: a low raw count + the pressure (bar) it corresponds to, and the same for a high point. **The low point must be the raw count at 4 mA and the high point the raw count at 20 mA** - typically the transmitter's zero and full-scale pressures (from its data sheet, or by injecting 4 mA and 20 mA with a loop calibrator). The admin screen's "Live reading" column shows each input's raw count, the pressure and loop current worked out from the calibration typed into that row, before it's saved.
- **Loop fault detection** (NAMUR NE43, `loopSignalErr` in `pressuremodule.go`): taking the calibration points as 4 mA and 20 mA, a signal below 3.6 mA (wire break, dead transmitter) or above 21 mA (short circuit, failed transmitter) makes that sensor unreadable - an emergency stop, and a latched pressure sensor fault that an operator must clear before the next delivery. Raw readings between the calibration points and those limits still extrapolate linearly rather than clamping.

The defaults in `DefaultConfig()` (`config.go`) are **placeholders** (a straight 0-65535 raw count mapped across an assumed full-scale bar figure per channel) - every channel needs real calibration against the actual module before its readings mean anything.

### Live data / simulation switch

The admin screen's **Live data feed** checkbox controls where every assigned channel's value comes from:

- **On** - values come from the CAN bus (`can0` is opened and polled at `pollPeriodMs`; comms status and any error show live on the admin screen).
- **Off** - the CAN socket is closed (nothing touches the bus), and the moment it's switched off, the last live reading for each assigned channel is copied once into an editable simulated value. Those values then show as number inputs on the admin screen's "Live Readings / Simulator" panel, adjustable in real time (each edit posts to `POST /api/can/sim`, debounced, independent of the main config form) to exercise the rest of the control system - stage reversal, safety interlocks, job completion - without any hardware attached.

This is also why the module defaults to simulation mode: it never touches `can0` until an operator has confirmed wiring and calibration and switched it on deliberately.

### What I could and couldn't verify here

I don't have real CAN hardware (or even a loadable `vcan` kernel module) in this environment, so I verified what's possible without it:
- The full request/response protocol logic, big-endian decoding, and calibration math are unit-tested (`canframe_test.go`, `pressuremodule_test.go`) against the exact bytes from your `cansend`/response example.
- The live/simulation switch, its snapshot-on-transition behavior, and the config file round-trip are also unit-tested.
- End-to-end, I confirmed (against the simulated IO, with the CAN interface absent) that: the module correctly reports a comms fault rather than crashing when `can0` doesn't exist; switching live on/off doesn't spam retries or leak the socket; and a simulated value set via the admin screen correctly flows through to the rest of the system (`/api/status`) via `CompositeIO`.
- What I could **not** verify here is an actual CAN frame going out over a wire and a real response coming back - `cansocket_linux.go`'s socket/bind/frame-layout code follows the standard, well-documented SocketCAN ABI, but its first real test will be on your CM5 hardware. Worth a quick sanity check there before relying on it: run the program with `-config` pointing somewhere writable, switch Live on from the admin screen, and confirm the "Pressure module: opened CAN interface can0" log line appears and the readings match `candump can0` alongside it.

## Roadmap: web-based relay/IO configuration

Relay wiring (which physical output each `RelayOutput` like `Valve1A`
refers to) is not yet editable from the web UI; for now it's set in code
(`DefaultConfig()` in `config.go`) and requires a rebuild/restart to
change. The CAN pressure module above is the first sensor to get
web-based channel assignment; the same pattern (a small per-device
config struct + DTO + admin card) is the template for wiring up relay
configuration and any further real sensor drivers as they're supplied.

## Wiring it to real hardware

Everything above the `IO` interface (`io.go`) is hardware-agnostic. This
is written to run on a custom Raspberry Pi CM5 based board. The CAN
pressure module (above) is the first real driver, wired in via
`CompositeIO`; everything else - relays and any pressure/temperature
sensor not assigned to the CAN module - is still simulated (`SimulatedIO`)
so the rest of the system - sequencing, synchronisation, safety
interlocks, the web UI, config persistence - can be developed and
demonstrated ahead of the remaining hardware drivers. To add another real
driver the same way:

1. Write a new type implementing `IO` (`SetRelay`, `RelayState`,
   `ReadPressureBar`, `ReadTempC`, `Close`) that talks to your actual I/O
   — e.g. a Modbus TCP/RTU remote I/O rack, EtherCAT slave, or direct
   GPIO, depending on what's on the skid — or follow the CAN module's
   pattern (a thin `CanTransport`-style interface plus a small
   `*Module` type) if it's simpler to layer it the same way instead of
   replacing `SimulatedIO` wholesale.
2. In `main.go`, wire it in - either replacing `NewSimulatedIO()`
   entirely, or layering it into `CompositeIO` alongside the pressure
   module the way `PressureModule` is layered in now.
3. Re-tune every value in `DefaultConfig()` (`config.go`) against the real
   machine: stroke timeout, pressure-spike threshold/window, pulse
   duration, and — most importantly — the safety limits. None of the
   defaults here are validated against a real machine.

## Safety notes (please read before connecting to real plant)

This program is a **process controller**, not a safety system. For a
compressed-hydrogen skid it should sit *behind*, not *instead of*, proper
hardwired protection:

- Pressure relief valves / burst discs sized for each stage and for the
  final delivery line, set below the equipment's certified rating.
- An emergency-stop circuit that de-energises the hydraulic power unit and
  all solenoid valves **independent of this software** (i.e. it must work
  even if the PC/PLC running this program has crashed or hung).
- Hydrogen leak detection and forced ventilation appropriate to the
  installation area, with hardwired shutdown on detection.
- Electrical equipment rated for the hazardous area classification of
  where it's installed (e.g. ATEX/IECEx if applicable).
- If this is a vehicle-refuelling application, review SAE J2601 / ISO
  19880-1 — the actual fuelling algorithm (temperature-compensated fill
  rate and final pressure) is more involved than "stop at a pressure or
  mass setpoint," and worth building against a certified reference rather
  than this simulation.

Have the full design (mechanical, hydraulic, electrical and this control
logic) reviewed by a qualified process/pressure-equipment engineer before
it goes anywhere near real hydrogen.

## Files

| File           | Purpose                                               |
|----------------|--------------------------------------------------------|
| `main.go`      | Entry point, wires IO -> Controller -> WebServer        |
| `config.go`    | All tunable parameters                                 |
| `io.go`        | Hardware abstraction + `SimulatedIO`                    |
| `stage.go`     | Per-ram reciprocating state machine                      |
| `controller.go`| Synchronisation, safety interlocks, job sequencing        |
| `gas.go`       | Pressure/temperature -> mass estimate                    |
| `configfile.go`| Load/save the editable config as human-readable JSON     |
| `canframe.go`  | CAN pressure module protocol (frame build/parse) - pure, hardware-free |
| `cansocket_linux.go` | Real SocketCAN driver (Linux/CM5)                  |
| `cansocket_other.go` | Stub so non-Linux builds still compile             |
| `pressuremodule.go`  | Polling, calibration, and the live/simulation switch |
| `compositeio.go`     | Layers the pressure module over the simulated base IO |
| `webserver.go` | REST API (`/api/status`, `/api/start`, `/api/stop`, `/api/clearfault`, `/api/config`, `/api/can/status`, `/api/can/sim`) |
| `web/index.html` | Front end (single embedded page, polls `/api/status` every 500 ms) |
| `web/admin.html` | Admin screen: timing/safety config, CAN module config, live readings/simulator |
| `*_test.go`    | Unit tests for the CAN protocol, calibration, and live/sim switch (no hardware needed) |
