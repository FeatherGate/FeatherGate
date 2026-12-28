# Third-party notices

Keep this file with copies of the gateway binary and the embedded console.
Versions of Go modules come from `go.mod` and `go.sum`. Console versions
come from `frontend/package-lock.json`. The inventory covers the default
Linux build and the JavaScript emitted into `web/dist`.

## Gateway executable

| Component | Version or source | Use | Upstream terms |
| --- | --- | --- | --- |
| Go runtime and standard library | Go 1.26.0 minimum, actual toolchain in `go version -m` output | Includes `time/tzdata` and vendored Go packages | BSD-3-Clause, Go patent grant and component notices below |
| `github.com/mattn/go-sqlite3` | v1.14.49 | SQLite driver via cgo | MIT |
| SQLite | 3.53.4, `sqlite3-binding.c` in the driver | Embedded database engine | Copyright disclaimer below |
| `golang.org/x/crypto` | v0.54.0 | Argon2 and BLAKE2b | BSD-3-Clause |
| `golang.org/x/image` | v0.47.0 | WebP, VP8, VP8L and RIFF | BSD-3-Clause |
| `golang.org/x/sys` | v0.49.0 | CPU feature detection, indirect dependency | BSD-3-Clause |

## Embedded console

| Component | Version | Code in the browser | Upstream terms |
| --- | --- | --- | --- |
| Vue (`vue`) | 3.5.40 | `@vue/shared`, `@vue/reactivity`, `@vue/runtime-core` and `@vue/runtime-dom` | MIT |
| Vite (`vite`) | 8.1.5 | `vite/modulepreload-polyfill` | MIT |
| `@vitejs/plugin-vue` | 6.0.8 | `plugin-vue:export-helper` | MIT |

Vite's production chunk metadata identifies the browser modules. The
build uses Rolldown 1.1.5 (MIT). TypeScript 6.0.3 (Apache-2.0), vue-tsc
3.4.5 (MIT) and playwright-core 1.66.1 (Apache-2.0) support development
and testing. See the lockfile for their transitive and platform-specific
dependencies. The console uses system fonts.

## Platform components

The Docker build statically links the GNU C Library and copies the system
CA bundle. The Linux/amd64 `golang:1.26-bookworm` image checked for this
inventory contained Go 1.26.12 and the following Debian packages.

| Component | Package version | Upstream terms |
| --- | --- | --- |
| GNU C Library (`libc6`, `libc6-dev`) | `2.36-9+deb12u15` | Mainly LGPL-2.1-or-later. See Debian's `libc6/copyright` for individual notices. |
| CA bundle (`ca-certificates`) | `20250419~deb12u2` | Mozilla certificate data, © Mozilla Contributors, MPL-2.0 |

The image carries this file, the project license and copies of the builder’s
libc6, compiler runtime and CA package notices in `/usr/share/doc/feathergate/`.
The builder tag can change. Before redistributing a build, check the
exact package versions, copyright files, corresponding sources and
materials needed to relink the binary. Compose runs `caddy:2-alpine`
as a separate service with its own notices.

## MIT license

The following copyright notices share the permission and warranty text
reproduced below.

```text
go-sqlite3
Copyright (c) 2014 Yasuhiro Matsumoto

Vue and the @vue runtime packages
Copyright (c) 2018-present, Yuxi (Evan) You
(c) 2018-present Yuxi (Evan) You and Vue contributors

Vite
Copyright (c) 2019-present, VoidZero Inc. and Vite contributors

@vitejs/plugin-vue
Copyright (c) 2019-present, Yuxi (Evan) You and Vite contributors

Rolldown
Copyright (c) 2024-present VoidZero Inc. & Contributors

Go runtime, amd64 memmove (derived from Inferno)
Copyright © 1994-1999 Lucent Technologies Inc. All rights reserved.
Revisions Copyright © 2000-2007 Vita Nuova Holdings Limited (www.vitanuova.com).  All rights reserved.
Portions Copyright 2009 The Go Authors. All rights reserved.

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
```

## SQLite

From the SQLite amalgamation included in go-sqlite3.

```text
The author disclaims copyright to this source code.  In place of
a legal notice, here is a blessing:

    May you do good and not evil.
    May you find forgiveness for yourself and forgive others.
    May you share freely, never taking more than you give.
```

## Go and golang.org/x packages

The Go distribution and the three `golang.org/x` modules above contain
the same `LICENSE` and `PATENTS` texts.

```text
Copyright 2009 The Go Authors.

Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions are
met:

   * Redistributions of source code must retain the above copyright
notice, this list of conditions and the following disclaimer.
   * Redistributions in binary form must reproduce the above
copyright notice, this list of conditions and the following disclaimer
in the documentation and/or other materials provided with the
distribution.
   * Neither the name of Google LLC nor the names of its
contributors may be used to endorse or promote products derived from
this software without specific prior written permission.

THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS
"AS IS" AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT
LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR
A PARTICULAR PURPOSE ARE DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT
OWNER OR CONTRIBUTORS BE LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL,
SPECIAL, EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT
LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE,
DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY
THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT
(INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE
OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.

Additional IP Rights Grant (Patents)

"This implementation" means the copyrightable works distributed by
Google as part of the Go project.

Google hereby grants to You a perpetual, worldwide, non-exclusive,
no-charge, royalty-free, irrevocable (except as stated in this section)
patent license to make, have made, use, offer to sell, sell, import,
transfer and otherwise run, modify and propagate the contents of this
implementation of Go, where such license applies only to those patent
claims, both currently owned or controlled by Google and acquired in
the future, licensable by Google that are necessarily infringed by this
implementation of Go.  This grant does not include claims that would be
infringed only as a consequence of further modification of this
implementation.  If you or your agent or exclusive licensee institute or
order or agree to the institution of patent litigation against any
entity (including a cross-claim or counterclaim in a lawsuit) alleging
that this implementation of Go or any code incorporated within this
implementation of Go constitutes direct or contributory patent
infringement, or inducement of patent infringement, then any patent
rights granted to you under this License for this implementation of Go
shall terminate as of the date such litigation is filed.
```

### Additional Go component notices

These excerpts come from the Go 1.26.12 and 1.27.3 Linux/amd64 source
distributions. Each toolchain lists its vendored package versions in
`src/vendor/modules.txt`. Its `lib/time/update.bash` specifies IANA data
release 2025c for Go 1.26.12 and 2026c for Go 1.27.3.

**IANA time zone data** (`lib/time/README`)

```text
The zoneinfo.zip archive contains time zone files compiled using
the code and data maintained as part of the IANA Time Zone Database.
The IANA asserts that the database is in the public domain.
```

**Sun Microsystems** (`src/math`)

```text
Copyright (C) 1993 by Sun Microsystems, Inc. All rights reserved.

Developed at SunPro, a Sun Microsystems, Inc. business.
Permission to use, copy, modify, and distribute this
software is freely granted, provided that this notice
is preserved.

Copyright (C) 2004 by Sun Microsystems, Inc. All rights reserved.

Permission to use, copy, modify, and distribute this
software is freely granted, provided that this notice
is preserved.
```

**Cephes** (`src/math/sin.go`)

```text
Copyright 1984, 1987, 1989, 1992, 2000 by Stephen L. Moshier

The readme file at http://netlib.sandia.gov/cephes/ says:
Some software in this archive may be from the book _Methods and
Programs for Mathematical Functions_ (Prentice-Hall or Simon & Schuster
International, 1989) or from the Cephes Mathematical Library, a
commercial product. In either event, it is copyrighted by the author.
What you see here may be used freely but it comes with no support or
guarantee.
```

**fiat-crypto**

The first copyright line comes from
`src/crypto/internal/fips140/edwards25519/scalar.go` in both Go versions.
The second notice appears in `src/crypto/internal/fips140/nistec/p256_ordinv.go`
in Go 1.27.3. Both carry the same terms.

```text
Copyright (c) 2015-2020 The fiat-crypto Authors. All rights reserved.
Copyright (c) 2015-2020 the fiat-crypto authors (see the AUTHORS file)
All rights reserved.

Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions are
met:

1. Redistributions of source code must retain the above copyright
notice, this list of conditions and the following disclaimer.

THIS SOFTWARE IS PROVIDED BY the fiat-crypto authors "AS IS"
AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT LIMITED TO,
THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR A PARTICULAR
PURPOSE ARE DISCLAIMED. IN NO EVENT SHALL Berkeley Software Design,
Inc. BE LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL, SPECIAL,
EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT LIMITED TO,
PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE, DATA, OR
PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY THEORY OF
LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT (INCLUDING
NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE OF THIS
SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
```
