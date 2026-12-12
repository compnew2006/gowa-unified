# NOTICE — Licensing of gowa-unified

This repository combines two projects under **two different licenses**.
GitHub labels this repository "MIT" because of the GOWA license file
(`LICENCE.txt`). That MIT license covers **only** the GOWA-derived code.
It does **not** cover the Gowa-Lite user interface.

## 1. GOWA-derived code — MIT License

All code derived from
[aldinokemal/go-whatsapp-web-multidevice](https://github.com/aldinokemal/go-whatsapp-web-multidevice)
— the gateway, the `src/` tree outside `src/internal/lite/ui/`, and the
build/packaging files — is under the MIT License.
See `LICENCE.txt` (Copyright (c) 2022 Aldino Kemal).

## 2. Gowa-Lite user interface — Proprietary License

The web interface served at `/` is the Gowa-Lite frontend, built from
[compnew2006/Gowa-Lite](https://github.com/compnew2006/Gowa-Lite) at
commit `9fea930408da4d2d5e91543094952f39c5269a79` and vendored under `src/internal/lite/ui/dist/`
(rebuilt by `scripts/rebuild-lite-ui.sh`, spec D5).

It is under the **Proprietary License of Gowa Lite**
(Copyright (c) 2026 Noiemany Mostafa Mohamed — all rights reserved).
The full text is copied verbatim in
`src/internal/lite/ui/LICENSE-GOWA-LITE`. In short:

- You may view the UI source for **evaluation purposes only**.
- Without a separate **written commercial license** from the copyright
  holder you may **not**: use it in production or commercially, provide
  it as a service to others, copy, modify, merge, publish, distribute,
  sublicense, sell, resell, rent, lease or lend it (or any part of it),
  offer it as a hosted service, or reverse engineer it (except where
  such a restriction is prohibited by applicable law).

## 3. Consequence for the combined binary

The single binary built from this repository contains both parts.
**Do not distribute the binary (or the vendored UI) to anyone —
commercially or otherwise — without a written commercial license for
the Gowa-Lite UI from its copyright holder.** The MIT license of the
GOWA part grants no right over the UI part.

Downloading and running the official GitHub release binaries is permitted for evaluation; production, commercial, or hosted use, redistribution, and sublicensing require a written commercial license from Noiemany Mostafa Mohamed.

The copyright holder of the Gowa-Lite UI is the owner of this
repository (@compnew2006). Only he can relicense the UI (for example
to MIT) or grant the commercial license.
