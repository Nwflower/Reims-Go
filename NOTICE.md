# Third-Party Notices

`Reims-Go` itself (Go backend and desktop frontend) is licensed under the Apache
License, Version 2.0 (see `LICENSE`). That license applies to Reims-Go's own code
only and is separate from the portable runtime bundle it invokes as an external
child process. Compatibility patches in the runtime repository are licensed
under terms compatible with their target upstream projects (see [runtime patch
licenses](https://github.com/yxc0915/reims-vgpu/blob/master/packaging/windows-runtime/patches/LICENSE)).

The Reims-Go desktop executable also incorporates open-source Go and frontend
libraries (including Wails, React, Radix UI, Lucide, Inter font, Go `golang.org/x`
packages, `klauspost/compress`, and `ulikunitz/xz`) under permissive licenses
(MIT, BSD, ISC, and SIL OFL 1.1); see `go.mod` and `frontend/package.json` for
the complete dependency list.

### go-toml v2

The MIT License (MIT)

Copyright (c) 2021 - 2023 Thomas Pelletier

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.

## Portable runtime

The portable runtime bundle (`reims-runtime-win-x64-<commit>.tar.zst`) contains
precompiled binaries built from the following upstream open-source projects.
Each runtime release ships the matching source package, `NOTICE.md`, and
`licenses/` (see `docs/portable-runtime-spec.md` §6):

1. **reims-vgpu / reims-ctl**
   - Upstream: https://github.com/steelbrain/reims-vgpu
   - License: `GPL-2.0-or-later OR LGPL-3.0-or-later`
2. **metal2vulkan / metal2vulkan-runtime**
   - Upstream: https://github.com/steelbrain/metal2vulkan
   - License: `GPL-2.0-or-later OR LGPL-3.0-or-later`
3. **reims-util**
   - Upstream: https://github.com/steelbrain/reims-util
   - License: `GPL-2.0-or-later OR LGPL-3.0-or-later`
4. **QEMU (qemu-reims-vgpu fork)**
   - Upstream: https://github.com/steelbrain/qemu-reims-vgpu
   - License: `GPL-2.0-only` / `GPL-2.0-or-later` (and component licenses in QEMU)
5. **MSYS2 CLANG64 runtime libraries, libva, Mesa vaon12**
   - Upstream: https://github.com/msys2/MINGW-packages
   - License: Respective open-source licenses of each packaged DLL (bundled under `licenses/msys2/` in the runtime archive)

No Apple proprietary files, macOS installers, recovery images, or SMC keys are
included in this repository or in any runtime bundle.
