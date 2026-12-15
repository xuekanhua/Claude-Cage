# Display Pixel Budget and On-Demand Background Throttling on Xtigervnc/noVNC

We improve browser and workbench smoothness on the existing `Xtigervnc + noVNC + display-governor + CageWheel` stack by bounding dynamic framebuffer total pixel count, pairing three display presets (Fast `1x`, Balanced `1.5x` capped around 3M pixels, Sharp `2x` capped around 5M pixels) with low-latency VNC encoding levels, aggressively suspending hidden display subscriptions and idle PulseAudio capture (`parec`), and raising default vCPU allocation recommendations on high-core Apple Silicon Macs.

## Considered Options

- **Rewriting GUI streaming onto WebRTC or hardware H.264 encoding**: Could reduce bandwidth on lossy WANs, but replaces the proven `Xtigervnc`, `xsettingsd` dynamic DPI, `display-governor`, `CageWheel` CDP scrolling, and native IME pipeline with high engineering risk and little benefit for local loopback / LAN usage.
- **Leaving dynamic display scaling uncapped under `balanced_display`**: Preserves native 1.5x density on ultra-wide or high-DPI windows, but pushes software-rendered framebuffers past 6.5M pixels (`3432x1899`), causing avoidable CPU and Tight/JPEG encoding spikes during fast scrolling.

## Consequences

- Large or high-DPI workbench windows automatically scale down smoothly once they hit the preset's total pixel budget instead of silently multiplying software-rendering cost.
- Fast (`1x`) mode lowers VNC encoding overhead (`qualityLevel=6, compressionLevel=1`) while Balanced and Sharp keep `qualityLevel=8, compressionLevel=2`.
- Muted audio disconnects `parec` immediately, and unmuted-but-idle sessions gate `parec` via PulseAudio sink-input events so background silence does not burn host/guest SSH and CPU wakeups.
- High-core Apple Silicon hosts receive higher default vCPU recommendations without overwriting existing user-configured `resource-limits.json` values.
