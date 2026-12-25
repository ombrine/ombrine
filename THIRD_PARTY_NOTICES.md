# Third-party notices

Ombrine is licensed under the Apache License, Version 2.0 (see `LICENSE`).
It includes code and data from the projects listed below. Their licences
require that these notices come with every copy of the software, in source
or binary form, so release archives ship this file next to `LICENSE`, and
the browser shows it on about:credits.

The first part lists what is compiled into the browser binaries, each
with its upstream, licence, copyright holders and where it lives in the
source tree. Licence texts that several components share in identical
form (Apache 2.0, MPL 2.0) are given once at the end. The last section
lists test data and development tools that are not part of the binaries.

For maintainers: this file is the canonical copy. After editing it, run
`go generate ./engine` to refresh the copy that about:credits embeds
(`engine/credits_notices.md`; a test checks that the two match). A test
also fails when a Go file outside the known list gains a "Ported from",
"a port of" or "Copyright" header, so new ports get a notice here.

## Summary

- Go standard library and runtime: BSD-3-Clause, The Go Authors
- golang.org/x/image, golang.org/x/net, golang.org/x/text: BSD-3-Clause,
  The Go Authors
- Go fonts (golang.org/x/image/font/gofont): BSD-3-Clause, Bigelow &
  Holmes Inc.
- Public Suffix List (inside golang.org/x/net/publicsuffix): MPL-2.0
- Chromium HSTS preload list (netload/hsts_preload.gz): BSD-3-Clause, The
  Chromium Authors
- Common CA Database (CCADB) certificate and CRL disclosures (used to
  build netload/revlist.gz): CDLA-Permissive-2.0, Common CA Database
- purego (github.com/ebitengine/purego; macOS and Linux builds):
  Apache-2.0, The Ebitengine Authors
- wazero (WebAssembly decoder and validator): Apache-2.0, wazero authors
- OpenSSL (AES and GHASH routines transliterated for Wasm intrinsics):
  Apache-2.0, The OpenSSL Project Authors
- libopus (Opus decoder and encoder): BSD-3-Clause, Xiph.Org and others
- libvpx (VP8 and VP9 decoders, VP8 encoder): BSD-3-Clause, The WebM
  Project authors
- libwebp (WebP lossy decoder arithmetic): BSD-3-Clause, Google Inc.
- OpenH264 (H.264 default scaling tables): BSD-2-Clause, Cisco Systems
- Independent JPEG Group's software (JPEG inverse DCT and colour
  conversion): IJG licence
- HarfBuzz (OpenType shaping algorithms): MIT ("Old MIT"), HarfBuzz
  authors
- Brotli (static dictionary and tables): MIT, the Brotli Authors
- fdlibm (JavaScript Math functions): Sun Microsystems notice
- Arm Optimized Routines (JavaScript Math functions): MIT, Arm Limited
- V8 (Date.parse rules and the expression text of JavaScript
  TypeErrors): BSD-3-Clause, the V8 project authors
- Chromium Blink Web Audio (OscillatorNode, PeriodicWave tables and
  DynamicsCompressorNode rendering): BSD-3-Clause, Google Inc. and The
  Chromium Authors
- libva (VA-API ABI definitions; Linux builds): MIT, Intel Corporation
- X Window System keysym tables (Linux builds): The Open Group / Digital
  Equipment Corporation notices
- Unicode Character Database, IDNA, UTS #39 and CLDR data: Unicode-3.0
- Adobe Glyph List: BSD-3-Clause, Adobe
- WHATWG standards (entity, encoding and user agent style sheet data):
  BSD-3-Clause, WHATWG (Apple, Google, Mozilla, Microsoft)
- pdf.js (CMYK conversion coefficients): Apache-2.0, Mozilla Foundation
- Readability (reader view scoring rules): Apache-2.0, Arc90 Inc, Mozilla
  and Contributors
- minimp3 (MP3 decoder): CC0-1.0

## Go standard library and runtime

- Upstream: https://go.dev/ (https://go.googlesource.com/go)
- Licence: BSD-3-Clause
- Copyright: Copyright 2009 The Go Authors.
- In Ombrine: every binary is linked with the Go runtime and standard
  library.

The same licence text, with the same copyright line, covers the Go
modules golang.org/x/image (v0.49.0), golang.org/x/net (v0.65.0) and
golang.org/x/text (v0.45.0), which are linked into every binary, and the
files purego copied from the Go runtime (see purego below). Go's
additional patent grant is in the PATENTS file of each of these
repositories.

```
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
```

## Go fonts

- Upstream: https://go.dev/blog/go-fonts (golang.org/x/image/font/gofont)
- Licence: BSD-3-Clause
- Copyright: Copyright (c) 2016 Bigelow & Holmes Inc.
- In Ombrine: the Go Regular, Medium, Bold, Italic, Mono and Smallcaps
  fonts are compiled in as fallback fonts (gfx/text/fontdb.go).

```
These fonts were created by the Bigelow & Holmes foundry specifically for the
Go project. See https://blog.golang.org/go-fonts for details.

They are licensed under the same open source license as the rest of the Go
project's software:

Copyright (c) 2016 Bigelow & Holmes Inc.. All rights reserved.

Distribution of this font is governed by the following license. If you do not
agree to this license, including the disclaimer, do not distribute or modify
this font.

Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions are met:

	* Redistributions of source code must retain the above copyright notice,
	  this list of conditions and the following disclaimer.

	* Redistributions in binary form must reproduce the above copyright notice,
	  this list of conditions and the following disclaimer in the documentation
	  and/or other materials provided with the distribution.

	* Neither the name of Google Inc. nor the names of its contributors may be
	  used to endorse or promote products derived from this software without
	  specific prior written permission.

DISCLAIMER: THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS
"AS IS" AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT LIMITED TO,
THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR A PARTICULAR PURPOSE
ARE DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT OWNER OR CONTRIBUTORS BE LIABLE
FOR ANY DIRECT, INDIRECT, INCIDENTAL, SPECIAL, EXEMPLARY, OR CONSEQUENTIAL
DAMAGES (INCLUDING, BUT NOT LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR
SERVICES; LOSS OF USE, DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER
CAUSED AND ON ANY THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY,
OR TORT (INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE
OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
```

## Public Suffix List

- Upstream: https://publicsuffix.org/
  (https://github.com/publicsuffix/list)
- Licence: MPL-2.0 (full text at the end of this file)
- Copyright: the PSL maintainers and contributors
- In Ombrine: compiled into golang.org/x/net/publicsuffix (data revision
  d6c92f1bbb7433e5db7b8405c25d4035fb8ff376, 2026-02-06), which cookies,
  site storage, the content blocker and other features use to find
  registrable domains. The list is used unmodified, and its source form
  is available at the addresses above.

```
This Source Code Form is subject to the terms of the Mozilla Public
License, v. 2.0. If a copy of the MPL was not distributed with this
file, You can obtain one at https://mozilla.org/MPL/2.0/.
```

## Chromium HSTS preload list

- Upstream: https://chromium.googlesource.com/chromium/src/+/main/net/http/transport_security_state_static.json
  (maintained through https://hstspreload.org/)
- Licence: BSD-3-Clause
- Copyright: Copyright 2012 The Chromium Authors.
- In Ombrine: the host names and include_subdomains flags of the
  force-https entries (revision 1fad90b6937e4cdab096e8bb9fc93f425771a590,
  2026-12-14), merged with Ombrine's own entries by
  netload/internal/hstsgen into netload/hsts_preload.gz, which the
  browser embeds as its built-in HSTS preload list. Pinning and test
  data are not used.

```
Copyright 2012 The Chromium Authors.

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
```

## Common CA Database (CCADB)

- Upstream: https://www.ccadb.org/resources
  (https://ccadb.my.salesforce-sites.com/ccadb/AllCertificateRecordsCSVFormatV5)
- Licence: Community Data License Agreement – Permissive, Version 2.0
  (CDLA-Permissive-2.0; https://cdla.dev/permissive-2-0/)
- Attribution: Common CA Database (CCADB), hosted by the Linux Foundation
- In Ombrine: netload/internal/crlgen reads CCADB's public certificate
  records, PEMs and CRL disclosures to fetch and verify public CA CRLs
  and build the embedded revocation list (netload/revlist.gz). The names
  and trademarks of the CCADB and its contributors are not used to
  endorse or promote Ombrine.

## purego

- Upstream: https://github.com/ebitengine/purego (v0.11.3)
- Licence: Apache-2.0 (full text at the end of this file); files copied
  from the Go runtime are under Go's BSD-3-Clause licence (above)
- Copyright: The Ebitengine Authors; The Go Authors
- In Ombrine: linked into the macOS builds (platform/darwin) and the Linux
  builds with hardware video (platform/vaapi). Not in Windows builds or
  Linux builds made with `-tags novaapi`.

## wazero

- Upstream: https://github.com/tetratelabs/wazero (v1.12.0)
- Licence: Apache-2.0 (full text at the end of this file)
- Copyright: Copyright 2020-2023 wazero authors
- In Ombrine: wasm/internal/wazero/ (binary decoder, validator, module
  representation, LEB128 and IEEE 754 helpers), modified for Ombrine as
  described in wasm/internal/wazero/README.md. wazero's LICENSE and
  NOTICE are kept in that directory.

wazero's NOTICE file:

```
wazero
Copyright 2020-2023 wazero authors
```

## OpenSSL

- Upstream: https://www.openssl.org/ (https://github.com/openssl/openssl),
  version 3.3.2
- Licence: Apache-2.0 (full text at the end of this file)
- Copyright: Copyright 2002-2022 and 2010-2024 The OpenSSL Project
  Authors. aes_core.c is based on rijndael-alg-fst.c 3.0 by Vincent
  Rijmen, Antoon Bosselaers and Paulo Barreto (public domain).
- In Ombrine: wasm/intrinsics_openssl.go, a Go transliteration of the
  WebAssembly bodies of AES_encrypt (crypto/aes/aes_core.c) and
  gcm_ghash_4bit (crypto/modes/gcm128.c) as compiled by Emscripten, used
  to run those functions when a module contains them byte for byte
  (wasm/intrinsics.go). The tests embed the same two compiled bodies.

## libopus

- Upstream: https://opus-codec.org/ (https://gitlab.xiph.org/xiph/opus),
  version 1.5.2
- Licence: BSD-3-Clause
- Copyright: Xiph.Org Foundation, Skype Limited, Octasic, Jean-Marc
  Valin, Timothy B. Terriberry, CSIRO, Gregory Maxwell, Mark Borgerding,
  Erik de Castro Lopo, Mozilla, Amazon (lines below)
- In Ombrine: media/codec/audio/opus/ (the decoder, the encoder and
  internal/celt, internal/silk, internal/ec are ports of libopus).

Copyright lines from the ported source files:

- Copyright (c) 2006-2011 Skype Limited. All rights reserved.
- Copyright (c) 2007-2008 CSIRO
- Copyright (c) 2007-2009 Xiph.Org Foundation
- Copyright (c) 2007-2010 Xiph.Org Foundation
- Copyright (c) 2007-2011 Xiph.Org Foundation
- Copyright (c) 2008-2009 Xiph.Org Foundation
- Copyright (c) 2010-2011 Xiph.Org Foundation, Skype Limited
- Copyright (c) 2011 Xiph.Org Foundation
- Copyright (c) 2011-2015 Xiph.Org Foundation
- Copyright (c) 2001-2011 Timothy B. Terriberry
- Copyright (c) 2007-2009 Timothy B. Terriberry
- Copyright (c) 2009 Timothy B. Terriberry
- Copyright (c) 2008 Gregory Maxwell
- Copyright (c) 2008-2009 Gregory Maxwell
- Copyright (c) 2003-2004 Mark Borgerding
- Copyright (c) 2017 Jean-Marc Valin

```
Copyright 2001-2023 Xiph.Org, Skype Limited, Octasic,
                    Jean-Marc Valin, Timothy B. Terriberry,
                    CSIRO, Gregory Maxwell, Mark Borgerding,
                    Erik de Castro Lopo, Mozilla, Amazon

Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions
are met:

- Redistributions of source code must retain the above copyright
notice, this list of conditions and the following disclaimer.

- Redistributions in binary form must reproduce the above copyright
notice, this list of conditions and the following disclaimer in the
documentation and/or other materials provided with the distribution.

- Neither the name of Internet Society, IETF or IETF Trust, nor the
names of specific contributors, may be used to endorse or promote
products derived from this software without specific prior written
permission.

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
```

Opus is subject to the royalty-free patent licenses which are specified
at https://opus-codec.org/license/.

## libvpx

- Upstream: https://chromium.googlesource.com/webm/libvpx
- Licence: BSD-3-Clause
- Copyright: Copyright (c) 2010, The WebM Project authors.
- In Ombrine: media/codec/video/vp8/ (decoder tables, filters, inverse
  transforms and decoding steps follow libvpx), media/codec/video/vp8enc/
  (encoder; constant tables, forward transforms and quantiser setup from
  libvpx), media/codec/video/vp9/ (VP9 decoder arithmetic bit-exact with
  libvpx).

```
Copyright (c) 2010, The WebM Project authors. All rights reserved.

Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions are
met:

  * Redistributions of source code must retain the above copyright
    notice, this list of conditions and the following disclaimer.

  * Redistributions in binary form must reproduce the above copyright
    notice, this list of conditions and the following disclaimer in
    the documentation and/or other materials provided with the
    distribution.

  * Neither the name of Google, nor the WebM Project, nor the names
    of its contributors may be used to endorse or promote products
    derived from this software without specific prior written
    permission.

THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS
"AS IS" AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT
LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR
A PARTICULAR PURPOSE ARE DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT
HOLDER OR CONTRIBUTORS BE LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL,
SPECIAL, EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT
LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE,
DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY
THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT
(INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE
OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
```

The WebM Project also grants a royalty-free patent licence for its codec
implementations; see the PATENTS file at
https://chromium.googlesource.com/webm/libvpx/+/refs/heads/main/PATENTS.

## libwebp

- Upstream: https://chromium.googlesource.com/webm/libwebp
- Licence: BSD-3-Clause
- Copyright: Copyright (c) 2010, Google Inc.
- In Ombrine: imagecodec/internal/webp/vp8/ (fixed-point YUV to RGB
  formulas, the "fancy" upsampler, and decoding arithmetic that follows
  libwebp's decoder).

```
Copyright (c) 2010, Google Inc. All rights reserved.

Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions are
met:

  * Redistributions of source code must retain the above copyright
    notice, this list of conditions and the following disclaimer.

  * Redistributions in binary form must reproduce the above copyright
    notice, this list of conditions and the following disclaimer in
    the documentation and/or other materials provided with the
    distribution.

  * Neither the name of Google nor the names of its contributors may
    be used to endorse or promote products derived from this software
    without specific prior written permission.

THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS
"AS IS" AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT
LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR
A PARTICULAR PURPOSE ARE DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT
HOLDER OR CONTRIBUTORS BE LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL,
SPECIAL, EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT
LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE,
DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY
THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT
(INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE
OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
```

## OpenH264

- Upstream: https://github.com/cisco/openh264
- Licence: BSD-2-Clause
- Copyright: Copyright (c) 2013, Cisco Systems
- In Ombrine: media/codec/video/h264syntax/tables.go (the default scaling
  lists of H.264 Tables 7-3 and 7-4, transcribed via the OpenH264 tables
  and checked against the specification).

```
Copyright (c) 2013, Cisco Systems
All rights reserved.

Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions are
met:

* Redistributions of source code must retain the above copyright notice,
  this list of conditions and the following disclaimer.

* Redistributions in binary form must reproduce the above copyright
  notice, this list of conditions and the following disclaimer in the
  documentation and/or other materials provided with the distribution.

THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS
"AS IS" AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT
LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR
A PARTICULAR PURPOSE ARE DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT
HOLDER OR CONTRIBUTORS BE LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL,
SPECIAL, EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT
LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE,
DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY
THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT
(INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE
OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
```

## Independent JPEG Group (libjpeg)

- Upstream: https://ijg.org/
- Licence: IJG
- Copyright: Copyright (C) 1991-2010, Thomas G. Lane, Guido Vollbeding
- In Ombrine: imagecodec/internal/jpeg/idct.go (a port of the libjpeg
  "islow" inverse DCT) and imagecodec/internal/jpeg/color.go (the
  libjpeg YCbCr to RGB fixed-point tables).

This software is based in part on the work of the Independent JPEG Group.

## HarfBuzz

- Upstream: https://github.com/harfbuzz/harfbuzz
- Licence: MIT ("Old MIT", SPDX MIT-Modern-Variant)
- Copyright: the HarfBuzz authors (lines below)
- In Ombrine: gfx/text/ot/ (the Arabic, Indic, Khmer, Myanmar and
  Universal Shaping Engine shapers, their state and configuration tables,
  the AAT morx processing and several lookup application rules follow
  HarfBuzz).

```
Copyright © 2010-2022  Google, Inc.
Copyright © 2015-2020  Ebrahim Byagowi
Copyright © 2019,2020  Facebook, Inc.
Copyright © 2012,2015  Mozilla Foundation
Copyright © 2011  Codethink Limited
Copyright © 2008,2010  Nokia Corporation and/or its subsidiary(-ies)
Copyright © 2009  Keith Stribley
Copyright © 2011  Martin Hosken and SIL International
Copyright © 2007  Chris Wilson
Copyright © 2005,2006,2020,2021,2022,2023  Behdad Esfahbod
Copyright © 2004,2007,2008,2009,2010,2013,2021,2022,2023  Red Hat, Inc.
Copyright © 1998-2005  David Turner and Werner Lemberg
Copyright © 2016  Igalia S.L.
Copyright © 2022  Matthias Clasen
Copyright © 2018,2021  Khaled Hosny
Copyright © 2018,2019,2020  Adobe, Inc
Copyright © 2013-2015  Alexei Podtelezhnikov

Permission is hereby granted, without written agreement and without
license or royalty fees, to use, copy, modify, and distribute this
software and its documentation for any purpose, provided that the
above copyright notice and the following two paragraphs appear in
all copies of this software.

IN NO EVENT SHALL THE COPYRIGHT HOLDER BE LIABLE TO ANY PARTY FOR
DIRECT, INDIRECT, SPECIAL, INCIDENTAL, OR CONSEQUENTIAL DAMAGES
ARISING OUT OF THE USE OF THIS SOFTWARE AND ITS DOCUMENTATION, EVEN
IF THE COPYRIGHT HOLDER HAS BEEN ADVISED OF THE POSSIBILITY OF SUCH
DAMAGE.

THE COPYRIGHT HOLDER SPECIFICALLY DISCLAIMS ANY WARRANTIES, INCLUDING,
BUT NOT LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND
FITNESS FOR A PARTICULAR PURPOSE.  THE SOFTWARE PROVIDED HEREUNDER IS
ON AN "AS IS" BASIS, AND THE COPYRIGHT HOLDER HAS NO OBLIGATION TO
PROVIDE MAINTENANCE, SUPPORT, UPDATES, ENHANCEMENTS, OR MODIFICATIONS.
```

## Brotli

- Upstream: https://github.com/google/brotli (format: RFC 7932)
- Licence: MIT
- Copyright: Copyright (c) 2009, 2010, 2013-2016 by the Brotli Authors.
- In Ombrine: the static dictionary (internal/brotli/dictionary.bin and
  gfx/text/internal/brotli/dictionary.bin, embedded) and the transform
  and context tables in the same packages. The decoders are Ombrine's
  own code.

```
Copyright (c) 2009, 2010, 2013-2016 by the Brotli Authors.

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in
all copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN
THE SOFTWARE.
```

## fdlibm

- Upstream: fdlibm 5.3 (https://www.netlib.org/fdlibm/; FreeBSD msun
  carries the same code). Expm1 and Log1p evaluate their polynomials in
  the order of Naohiko Shimizu's 1997 modification, which is distributed
  under the same notice (for example in the GNU C Library's
  sysdeps/ieee754/dbl-64 files).
- Licence: Sun Microsystems permissive notice (SPDX SunPro)
- Copyright: Copyright (C) 1993 by Sun Microsystems, Inc.
- In Ombrine: js/internal/jsmath/fdlibm.go (expm1, log1p, sinh, cosh,
  tanh, asinh, acosh, atanh and log10 for JavaScript's Math).

```
Copyright (C) 1993 by Sun Microsystems, Inc. All rights reserved.

Developed at SunPro, a Sun Microsystems, Inc. business.
Permission to use, copy, modify, and distribute this
software is freely granted, provided that this notice
is preserved.

Modified by Naohiko Shimizu/Tokai University, Japan 1997/08/25,
for performance improvement on pipelined processors.
```

## Arm Optimized Routines

- Upstream: https://github.com/ARM-software/optimized-routines
- Licence: MIT OR Apache-2.0 WITH LLVM-exception (used here under MIT)
- Copyright: Copyright (c) 2018-2026, Arm Limited.
- In Ombrine: js/internal/jsmath/arm.go and armdata.go (exp, log, log2
  and pow for JavaScript's Math).

```
Copyright (c) 2018-2026, Arm Limited.

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in
all copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```

## V8

- Upstream: https://chromium.googlesource.com/v8/v8
- Licence: BSD-3-Clause
- Copyright: Copyright 2011 and 2012 the V8 project authors.
- In Ombrine: js/builtins_date.go (the Date.parse rules, adapted from
  src/date/dateparser.h, dateparser-inl.h and dateparser.cc) and
  js/callprinter.go (the text that names a failing expression in
  TypeErrors, adapted from CallPrinter in src/ast/prettyprinter.cc).

```
Copyright 2006-2011, the V8 project authors. All rights reserved.
Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions are
met:

    * Redistributions of source code must retain the above copyright
      notice, this list of conditions and the following disclaimer.
    * Redistributions in binary form must reproduce the above
      copyright notice, this list of conditions and the following
      disclaimer in the documentation and/or other materials provided
      with the distribution.
    * Neither the name of Google Inc. nor the names of its
      contributors may be used to endorse or promote products derived
      from this software without specific prior written permission.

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
```

## Chromium Blink Web Audio

- Upstream: https://chromium.googlesource.com/chromium/src/+/main/third_party/blink/renderer/
- Licence: BSD-3-Clause
- Copyright: Copyright (C) 2011 Google Inc. All rights reserved.;
  Copyright 2020, 2022 and 2026 The Chromium Authors.
- In Ombrine: media/webaudio/blink_compressor.go (the
  DynamicsCompressorNode, adapted from platform/audio/dynamics_compressor.cc
  and modules/webaudio/dynamics_compressor_handler.cc) and
  media/webaudio/blink_oscillator.go (OscillatorNode rendering and the
  PeriodicWave band-limited tables, adapted from
  modules/webaudio/oscillator_handler.cc,
  modules/webaudio/cpu/x86/oscillator_kernel_sse2.cc and
  modules/webaudio/periodic_wave_handler.cc), ported to Go so that the
  rendered samples match Chromium's.

dynamics_compressor.cc:

```
Copyright (C) 2011 Google Inc. All rights reserved.

Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions
are met:

1.  Redistributions of source code must retain the above copyright
    notice, this list of conditions and the following disclaimer.
2.  Redistributions in binary form must reproduce the above copyright
    notice, this list of conditions and the following disclaimer in the
    documentation and/or other materials provided with the distribution.
3.  Neither the name of Apple Computer, Inc. ("Apple") nor the names of
    its contributors may be used to endorse or promote products derived
    from this software without specific prior written permission.

THIS SOFTWARE IS PROVIDED BY APPLE AND ITS CONTRIBUTORS "AS IS" AND ANY
EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT LIMITED TO, THE IMPLIED
WARRANTIES OF MERCHANTABILITY AND FITNESS FOR A PARTICULAR PURPOSE ARE
DISCLAIMED. IN NO EVENT SHALL APPLE OR ITS CONTRIBUTORS BE LIABLE FOR ANY
DIRECT, INDIRECT, INCIDENTAL, SPECIAL, EXEMPLARY, OR CONSEQUENTIAL DAMAGES
(INCLUDING, BUT NOT LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES;
LOSS OF USE, DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND
ON ANY THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT
(INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE OF
THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
```

The other files (Chromium's LICENSE):

```
Copyright 2015 The Chromium Authors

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
```

## libva

- Upstream: https://github.com/intel/libva (2.x headers)
- Licence: MIT
- Copyright: Copyright (c) 2007-2024 Intel Corporation.
- In Ombrine: platform/vaapi/types.go (Go mirrors of the va/va.h and
  va/va_enc_h264.h ABI); Linux builds only.

```
Copyright (c) 2007-2024 Intel Corporation. All Rights Reserved.

Permission is hereby granted, free of charge, to any person obtaining a
copy of this software and associated documentation files (the
"Software"), to deal in the Software without restriction, including
without limitation the rights to use, copy, modify, merge, publish,
distribute, sub license, and/or sell copies of the Software, and to
permit persons to whom the Software is furnished to do so, subject to
the following conditions:

The above copyright notice and this permission notice (including the
next paragraph) shall be included in all copies or substantial portions
of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS
OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF
MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NON-INFRINGEMENT.
IN NO EVENT SHALL INTEL AND/OR ITS SUPPLIERS BE LIABLE FOR
ANY CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER IN AN ACTION OF CONTRACT,
TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN CONNECTION WITH THE
SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.
```

## X Window System keysyms

- Upstream: X11/keysymdef.h and X11/XF86keysym.h from xorgproto
  (https://gitlab.freedesktop.org/xorg/proto/xorgproto)
- Licence: X11-style permissive notices of The Open Group and Digital
  Equipment Corporation
- Copyright: Copyright 1987, 1994, 1998 The Open Group; Copyright 1987 by
  Digital Equipment Corporation, Maynard, Massachusetts
- In Ombrine: platform/internal/keysym/names_table.go and ucs_table.go
  (keysym names and their Unicode mappings); Linux builds only.

```
Copyright 1987, 1994, 1998  The Open Group

Permission to use, copy, modify, distribute, and sell this software and its
documentation for any purpose is hereby granted without fee, provided that
the above copyright notice appear in all copies and that both that
copyright notice and this permission notice appear in supporting
documentation.

The above copyright notice and this permission notice shall be included
in all copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS
OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF
MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT.
IN NO EVENT SHALL THE OPEN GROUP BE LIABLE FOR ANY CLAIM, DAMAGES OR
OTHER LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE,
ARISING FROM, OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR
OTHER DEALINGS IN THE SOFTWARE.

Except as contained in this notice, the name of The Open Group shall
not be used in advertising or otherwise to promote the sale, use or
other dealings in this Software without prior written authorization
from The Open Group.


Copyright 1987 by Digital Equipment Corporation, Maynard, Massachusetts

                        All Rights Reserved

Permission to use, copy, modify, and distribute this software and its
documentation for any purpose and without fee is hereby granted,
provided that the above copyright notice appear in all copies and that
both that copyright notice and this permission notice appear in
supporting documentation, and that the name of Digital not be
used in advertising or publicity pertaining to distribution of the
software without specific, written prior permission.

DIGITAL DISCLAIMS ALL WARRANTIES WITH REGARD TO THIS SOFTWARE, INCLUDING
ALL IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS, IN NO EVENT SHALL
DIGITAL BE LIABLE FOR ANY SPECIAL, INDIRECT OR CONSEQUENTIAL DAMAGES OR
ANY DAMAGES WHATSOEVER RESULTING FROM LOSS OF USE, DATA OR PROFITS,
WHETHER IN AN ACTION OF CONTRACT, NEGLIGENCE OR OTHER TORTIOUS ACTION,
ARISING OUT OF OR IN CONNECTION WITH THE USE OR PERFORMANCE OF THIS
SOFTWARE.
```

## Unicode data

- Upstream: https://www.unicode.org/ (Unicode Character Database, UTS #46
  IDNA mapping table, UTS #39 confusables) and https://cldr.unicode.org/
  (Common Locale Data Repository)
- Licence: Unicode-3.0
- Copyright: Copyright © Unicode, Inc.
- In Ombrine (tables generated from these files, some reduced or
  reorganised, so the data is modified from the originals):
  - gfx/text/segment/tables.go, js/internal/segment/tables.go (line
    breaking, segmentation, East Asian width, emoji and bidi properties,
    Unicode 15.1)
  - gfx/text/ot/ucd_tables.go (scripts, Indic syllabic categories, joining
    types and other character properties)
  - js/regexp/unicode_tables.go (properties for regular expressions)
  - internal/whatwgurl/uts46_tables.go (IDNA mapping, Unicode 18.0)
  - contentblock/confusables_tr39.go (UTS #39 confusables, Unicode 18.0)
  - js/intl_displaynames.bin, js/intl_units.bin and js/intl_data.go
    (abridged CLDR locale data for Intl)
  - ui/langnames_table.go (CLDR language display names for the UI) and
    the plural rules and number and date formats in internal/i18n

The Unicode tables inside golang.org/x/text are also derived from Unicode
data.

```
UNICODE LICENSE V3

COPYRIGHT AND PERMISSION NOTICE

Copyright © 1991-2026 Unicode, Inc.

NOTICE TO USER: Carefully read the following legal agreement. BY
DOWNLOADING, INSTALLING, COPYING OR OTHERWISE USING DATA FILES, AND/OR
SOFTWARE, YOU UNEQUIVOCALLY ACCEPT, AND AGREE TO BE BOUND BY, ALL OF THE
TERMS AND CONDITIONS OF THIS AGREEMENT. IF YOU DO NOT AGREE, DO NOT
DOWNLOAD, INSTALL, COPY, DISTRIBUTE OR USE THE DATA FILES OR SOFTWARE.

Permission is hereby granted, free of charge, to any person obtaining a
copy of data files and any associated documentation (the "Data Files") or
software and any associated documentation (the "Software") to deal in the
Data Files or Software without restriction, including without limitation
the rights to use, copy, modify, merge, publish, distribute, and/or sell
copies of the Data Files or Software, and to permit persons to whom the
Data Files or Software are furnished to do so, provided that either (a)
this copyright and permission notice appear with all copies of the Data
Files or Software, or (b) this copyright and permission notice appear in
associated Documentation.

THE DATA FILES AND SOFTWARE ARE PROVIDED "AS IS", WITHOUT WARRANTY OF ANY
KIND, EXPRESS OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF
MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT OF
THIRD PARTY RIGHTS.

IN NO EVENT SHALL THE COPYRIGHT HOLDER OR HOLDERS INCLUDED IN THIS NOTICE
BE LIABLE FOR ANY CLAIM, OR ANY SPECIAL INDIRECT OR CONSEQUENTIAL DAMAGES,
OR ANY DAMAGES WHATSOEVER RESULTING FROM LOSS OF USE, DATA OR PROFITS,
WHETHER IN AN ACTION OF CONTRACT, NEGLIGENCE OR OTHER TORTIOUS ACTION,
ARISING OUT OF OR IN CONNECTION WITH THE USE OR PERFORMANCE OF THE DATA
FILES OR SOFTWARE.

Except as contained in this notice, the name of a copyright holder shall
not be used in advertising or otherwise to promote the sale, use or other
dealings in these Data Files or Software without prior written
authorization of the copyright holder.

SPDX-License-Identifier: Unicode-3.0
```

## Adobe Glyph List

- Upstream: https://github.com/adobe-type-tools/agl-aglfn
- Licence: BSD-3-Clause
- Copyright: Copyright 2002-2019 Adobe (http://www.adobe.com/).
- In Ombrine: pdffont/agl_data.go (glyph name to Unicode mappings from
  the Adobe Glyph List and zapfdingbats.txt). The TeX glyph names in
  pdffont/texnames.go are Ombrine's own.

```
Copyright 2002-2019 Adobe (http://www.adobe.com/).

Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions are
met:

Redistributions of source code must retain the above copyright notice,
this list of conditions and the following disclaimer.

Redistributions in binary form must reproduce the above copyright
notice, this list of conditions and the following disclaimer in the
documentation and/or other materials provided with the distribution.

Neither the name of Adobe nor the names of its contributors may be used
to endorse or promote products derived from this software without
specific prior written permission.

THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS
"AS IS" AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT
LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR
A PARTICULAR PURPOSE ARE DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT
HOLDER OR CONTRIBUTORS BE LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL,
SPECIAL, EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT
LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE,
DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY
THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT
(INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE
OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
```

## WHATWG standards

- Upstream: https://html.spec.whatwg.org/ and
  https://encoding.spec.whatwg.org/
- Licence: the standards are under CC-BY-4.0; portions incorporated into
  source code are under BSD-3-Clause
- Copyright: Copyright © WHATWG (Apple, Google, Mozilla, Microsoft).
- In Ombrine: html/entities_table.go (named character references, from
  entities.json), netload/whatwgenc_tables.go (the Encoding Standard's
  indexes), css/ua.css (the user agent style sheet, following the HTML
  Standard's Rendering section), html/modes.go (the quirks mode doctype
  list).

```
Copyright © WHATWG (Apple, Google, Mozilla, Microsoft).

Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions are
met:

1. Redistributions of source code must retain the above copyright
   notice, this list of conditions and the following disclaimer.

2. Redistributions in binary form must reproduce the above copyright
   notice, this list of conditions and the following disclaimer in the
   documentation and/or other materials provided with the distribution.

3. Neither the name of the copyright holder nor the names of its
   contributors may be used to endorse or promote products derived from
   this software without specific prior written permission.

THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS
"AS IS" AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT
LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR
A PARTICULAR PURPOSE ARE DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT
HOLDER OR CONTRIBUTORS BE LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL,
SPECIAL, EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT
LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE,
DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY
THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT
(INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE
OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
```

## pdf.js

- Upstream: https://github.com/mozilla/pdf.js
- Licence: Apache-2.0 (full text at the end of this file)
- Copyright: Copyright 2012 Mozilla Foundation
- In Ombrine: pdfrender/color.go (the polynomial coefficients of the CMYK
  to RGB conversion).

## Readability

- Upstream: https://github.com/mozilla/readability
- Licence: Apache-2.0 (full text at the end of this file)
- Copyright: Copyright (c) 2010 Arc90 Inc; Copyright (c) 2010-2026
  Mozilla and Contributors
- In Ombrine: reader/extract.go (the content scoring rules and the
  patterns that classify page elements follow Readability).

Readability's NOTICE file:

```
Readability
Copyright (c) 2010 Arc90 Inc
Copyright (c) 2010-2026 Mozilla and Contributors
```

## minimp3

- Upstream: https://github.com/lieff/minimp3
- Licence: CC0-1.0 (public domain dedication; no notice required)
- In Ombrine: media/codec/audio/mp3/ (the decoder is a Go translation of
  minimp3, and its tables follow minimp3's layout). Credited with thanks.

## Specifications and interface definitions

These are credited for completeness. Ombrine contains constants, tables
or layouts from them, written from the published documents; no source
code was copied.

- AV1 Bitstream and Decoding Process Specification, Alliance for Open
  Media (https://github.com/AOMediaCodec/av1-spec):
  imagecodec/internal/avif/av1/ (tables generated from the specification)
- RFC 6386 (VP8), RFC 6716 and RFC 8251 (Opus), RFC 7932 (Brotli), ISO/IEC
  14496-3 (AAC), ISO/IEC 11172-3 and 13818-3 (MP3), the Vorbis I
  specification, ISO 32000 (PDF), ITU-T T.4 and T.88: tables in the
  corresponding decoders
- Wayland protocol descriptions (wayland.xml and the wayland-protocols
  extensions; MIT): request and event signatures in platform/wayland/
- PipeWire and SPA headers (MIT): constants and layouts in
  platform/pipewire/
- Linux UAPI headers videodev2.h and asm-generic/ioctl.h
  ((GPL-2.0+ WITH Linux-syscall-note) OR BSD-3-Clause): constants and
  struct layouts in platform/v4l2/ and platform/v4l2m2m/
- Chromium's download_file_types.asciipb (BSD-3-Clause, The Chromium
  Authors): the list of dangerous file extensions in download/danger.go

## Test data and tools, not distributed in binaries

The following are only used by tests or by development tools in the
source tree. They are not compiled into the browser.

- WebAssembly 2.0 spec test suite (SIMD included) and the threads
  proposal tests, converted by wast2json, from wazero (Apache-2.0):
  wasm/internal/wazero/testdata/spectest/v2/ and threads/
- WebAssembly 3.0 and proposal spec tests (exception handling, legacy
  exceptions, tail calls, typed function references, GC, extended
  constant expressions, multi-memory, memory64, relaxed SIMD) from the
  WebAssembly testsuite repository (https://github.com/WebAssembly/testsuite;
  Apache-2.0, WebAssembly Community Group contributors), converted by
  wasm-tools json-from-wast and wast2json:
  wasm/internal/wazero/testdata/spectest/ (one directory per suite; see
  wasm/internal/wazero/README.md)
- Images from the Go source tree (BSD-3-Clause, The Go Authors) and
  PngSuite by Willem van Schaik (free use): imagecodec/testdata/gif/,
  imagecodec/testdata/png/
- AVIF test images: libavif test data (BSD-2-Clause, Copyright 2019 Joe
  Drago and libavif authors), Kodak images, frames from Cosmos Laundromat
  (CC-BY-3.0, Blender Foundation), sRGB2014.icc (International Color
  Consortium); see imagecodec/testdata/avif/README.md
- Font samples: the Go fonts, a DejaVu subset, a Noto Sans CJK subset,
  Comic Neue, Font Awesome and a MathJax font (gfx/text/woff/testdata,
  gfx/text/sfnt/testdata, pdffont/testdata)
- Media samples encoded with FFmpeg, libvpx, libaom, x264, x265, LAME,
  libopus and libvorbis from synthetic sources, and scaled frames of the
  Xiph "foreman" test sequence (media/.../testdata)
- Reference transcriptions of libvpx functions used to check bit
  exactness (BSD-3-Clause, The WebM Project authors):
  media/codec/video/vp9/internal/ipred/ref_test.go and
  media/codec/video/vp9/internal/mc/ref_test.go
- libsrtp reference packets (BSD-3-Clause, Cisco Systems) in the SRTP
  tests; W3C WebAuthn test vectors (webauthn/testdata); xkb keymaps
  compiled from xkeyboard-config (platform/internal/xkb/testdata); V8
  Math results (js/internal/jsmath/testdata/v8.txt)
- Web Platform Tests expectations (testdata/wpt/expectations; the tests
  themselves are read from a separate checkout) and the wptserve handlers
  reimplemented in Go for the test server (internal/wpt; BSD-3-Clause,
  web-platform-tests contributors)
- External suites read from separate checkouts and never stored in the
  repository: test262, html5lib-tests, the Khronos WebGL conformance
  tests, the RFC 6716 Opus test vectors, FFmpeg FATE samples, ITU-T G.722
  vectors, EasyList and other filter lists
- cmd/wasmdemo/wasm_exec.js (BSD-3-Clause, The Go Authors), used by the
  WebAssembly demo server only
- Reference wave table and sample sums rendered by Chromium, used to
  check that the Web Audio port matches it
  (media/webaudio/testdata/chromium_triangle_4096_r30.f32 and the
  values in media/webaudio/fingerprint_test.go)

## Licence texts

### Apache License 2.0

Applies to purego, wazero, pdf.js and Readability (and to Ombrine itself).

```
                                 Apache License
                           Version 2.0, January 2004
                        http://www.apache.org/licenses/

   TERMS AND CONDITIONS FOR USE, REPRODUCTION, AND DISTRIBUTION

   1. Definitions.

      "License" shall mean the terms and conditions for use, reproduction,
      and distribution as defined by Sections 1 through 9 of this document.

      "Licensor" shall mean the copyright owner or entity authorized by
      the copyright owner that is granting the License.

      "Legal Entity" shall mean the union of the acting entity and all
      other entities that control, are controlled by, or are under common
      control with that entity. For the purposes of this definition,
      "control" means (i) the power, direct or indirect, to cause the
      direction or management of such entity, whether by contract or
      otherwise, or (ii) ownership of fifty percent (50%) or more of the
      outstanding shares, or (iii) beneficial ownership of such entity.

      "You" (or "Your") shall mean an individual or Legal Entity
      exercising permissions granted by this License.

      "Source" form shall mean the preferred form for making modifications,
      including but not limited to software source code, documentation
      source, and configuration files.

      "Object" form shall mean any form resulting from mechanical
      transformation or translation of a Source form, including but
      not limited to compiled object code, generated documentation,
      and conversions to other media types.

      "Work" shall mean the work of authorship, whether in Source or
      Object form, made available under the License, as indicated by a
      copyright notice that is included in or attached to the work
      (an example is provided in the Appendix below).

      "Derivative Works" shall mean any work, whether in Source or Object
      form, that is based on (or derived from) the Work and for which the
      editorial revisions, annotations, elaborations, or other modifications
      represent, as a whole, an original work of authorship. For the purposes
      of this License, Derivative Works shall not include works that remain
      separable from, or merely link (or bind by name) to the interfaces of,
      the Work and Derivative Works thereof.

      "Contribution" shall mean any work of authorship, including
      the original version of the Work and any modifications or additions
      to that Work or Derivative Works thereof, that is intentionally
      submitted to Licensor for inclusion in the Work by the copyright owner
      or by an individual or Legal Entity authorized to submit on behalf of
      the copyright owner. For the purposes of this definition, "submitted"
      means any form of electronic, verbal, or written communication sent
      to the Licensor or its representatives, including but not limited to
      communication on electronic mailing lists, source code control systems,
      and issue tracking systems that are managed by, or on behalf of, the
      Licensor for the purpose of discussing and improving the Work, but
      excluding communication that is conspicuously marked or otherwise
      designated in writing by the copyright owner as "Not a Contribution."

      "Contributor" shall mean Licensor and any individual or Legal Entity
      on behalf of whom a Contribution has been received by Licensor and
      subsequently incorporated within the Work.

   2. Grant of Copyright License. Subject to the terms and conditions of
      this License, each Contributor hereby grants to You a perpetual,
      worldwide, non-exclusive, no-charge, royalty-free, irrevocable
      copyright license to reproduce, prepare Derivative Works of,
      publicly display, publicly perform, sublicense, and distribute the
      Work and such Derivative Works in Source or Object form.

   3. Grant of Patent License. Subject to the terms and conditions of
      this License, each Contributor hereby grants to You a perpetual,
      worldwide, non-exclusive, no-charge, royalty-free, irrevocable
      (except as stated in this section) patent license to make, have made,
      use, offer to sell, sell, import, and otherwise transfer the Work,
      where such license applies only to those patent claims licensable
      by such Contributor that are necessarily infringed by their
      Contribution(s) alone or by combination of their Contribution(s)
      with the Work to which such Contribution(s) was submitted. If You
      institute patent litigation against any entity (including a
      cross-claim or counterclaim in a lawsuit) alleging that the Work
      or a Contribution incorporated within the Work constitutes direct
      or contributory patent infringement, then any patent licenses
      granted to You under this License for that Work shall terminate
      as of the date such litigation is filed.

   4. Redistribution. You may reproduce and distribute copies of the
      Work or Derivative Works thereof in any medium, with or without
      modifications, and in Source or Object form, provided that You
      meet the following conditions:

      (a) You must give any other recipients of the Work or
          Derivative Works a copy of this License; and

      (b) You must cause any modified files to carry prominent notices
          stating that You changed the files; and

      (c) You must retain, in the Source form of any Derivative Works
          that You distribute, all copyright, patent, trademark, and
          attribution notices from the Source form of the Work,
          excluding those notices that do not pertain to any part of
          the Derivative Works; and

      (d) If the Work includes a "NOTICE" text file as part of its
          distribution, then any Derivative Works that You distribute must
          include a readable copy of the attribution notices contained
          within such NOTICE file, excluding those notices that do not
          pertain to any part of the Derivative Works, in at least one
          of the following places: within a NOTICE text file distributed
          as part of the Derivative Works; within the Source form or
          documentation, if provided along with the Derivative Works; or,
          within a display generated by the Derivative Works, if and
          wherever such third-party notices normally appear. The contents
          of the NOTICE file are for informational purposes only and
          do not modify the License. You may add Your own attribution
          notices within Derivative Works that You distribute, alongside
          or as an addendum to the NOTICE text from the Work, provided
          that such additional attribution notices cannot be construed
          as modifying the License.

      You may add Your own copyright statement to Your modifications and
      may provide additional or different license terms and conditions
      for use, reproduction, or distribution of Your modifications, or
      for any such Derivative Works as a whole, provided Your use,
      reproduction, and distribution of the Work otherwise complies with
      the conditions stated in this License.

   5. Submission of Contributions. Unless You explicitly state otherwise,
      any Contribution intentionally submitted for inclusion in the Work
      by You to the Licensor shall be under the terms and conditions of
      this License, without any additional terms or conditions.
      Notwithstanding the above, nothing herein shall supersede or modify
      the terms of any separate license agreement you may have executed
      with Licensor regarding such Contributions.

   6. Trademarks. This License does not grant permission to use the trade
      names, trademarks, service marks, or product names of the Licensor,
      except as required for reasonable and customary use in describing the
      origin of the Work and reproducing the content of the NOTICE file.

   7. Disclaimer of Warranty. Unless required by applicable law or
      agreed to in writing, Licensor provides the Work (and each
      Contributor provides its Contributions) on an "AS IS" BASIS,
      WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or
      implied, including, without limitation, any warranties or conditions
      of TITLE, NON-INFRINGEMENT, MERCHANTABILITY, or FITNESS FOR A
      PARTICULAR PURPOSE. You are solely responsible for determining the
      appropriateness of using or redistributing the Work and assume any
      risks associated with Your exercise of permissions under this License.

   8. Limitation of Liability. In no event and under no legal theory,
      whether in tort (including negligence), contract, or otherwise,
      unless required by applicable law (such as deliberate and grossly
      negligent acts) or agreed to in writing, shall any Contributor be
      liable to You for damages, including any direct, indirect, special,
      incidental, or consequential damages of any character arising as a
      result of this License or out of the use or inability to use the
      Work (including but not limited to damages for loss of goodwill,
      work stoppage, computer failure or malfunction, or any and all
      other commercial damages or losses), even if such Contributor
      has been advised of the possibility of such damages.

   9. Accepting Warranty or Additional Liability. While redistributing
      the Work or Derivative Works thereof, You may choose to offer,
      and charge a fee for, acceptance of support, warranty, indemnity,
      or other liability obligations and/or rights consistent with this
      License. However, in accepting such obligations, You may act only
      on Your own behalf and on Your sole responsibility, not on behalf
      of any other Contributor, and only if You agree to indemnify,
      defend, and hold each Contributor harmless for any liability
      incurred by, or claims asserted against, such Contributor by reason
      of your accepting any such warranty or additional liability.

   END OF TERMS AND CONDITIONS

   APPENDIX: How to apply the Apache License to your work.

      To apply the Apache License to your work, attach the following
      boilerplate notice, with the fields enclosed by brackets "[]"
      replaced with your own identifying information. (Don't include
      the brackets!)  The text should be enclosed in the appropriate
      comment syntax for the file format. We also recommend that a
      file or class name and description of purpose be included on the
      same "printed page" as the copyright notice for easier
      identification within third-party archives.

   Copyright [yyyy] [name of copyright owner]

   Licensed under the Apache License, Version 2.0 (the "License");
   you may not use this file except in compliance with the License.
   You may obtain a copy of the License at

       http://www.apache.org/licenses/LICENSE-2.0

   Unless required by applicable law or agreed to in writing, software
   distributed under the License is distributed on an "AS IS" BASIS,
   WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
   See the License for the specific language governing permissions and
   limitations under the License.
```

### Mozilla Public License 2.0

Applies to the Public Suffix List data.

```
Mozilla Public License Version 2.0
==================================

1. Definitions
--------------

1.1. "Contributor"
    means each individual or legal entity that creates, contributes to
    the creation of, or owns Covered Software.

1.2. "Contributor Version"
    means the combination of the Contributions of others (if any) used
    by a Contributor and that particular Contributor's Contribution.

1.3. "Contribution"
    means Covered Software of a particular Contributor.

1.4. "Covered Software"
    means Source Code Form to which the initial Contributor has attached
    the notice in Exhibit A, the Executable Form of such Source Code
    Form, and Modifications of such Source Code Form, in each case
    including portions thereof.

1.5. "Incompatible With Secondary Licenses"
    means

    (a) that the initial Contributor has attached the notice described
        in Exhibit B to the Covered Software; or

    (b) that the Covered Software was made available under the terms of
        version 1.1 or earlier of the License, but not also under the
        terms of a Secondary License.

1.6. "Executable Form"
    means any form of the work other than Source Code Form.

1.7. "Larger Work"
    means a work that combines Covered Software with other material, in 
    a separate file or files, that is not Covered Software.

1.8. "License"
    means this document.

1.9. "Licensable"
    means having the right to grant, to the maximum extent possible,
    whether at the time of the initial grant or subsequently, any and
    all of the rights conveyed by this License.

1.10. "Modifications"
    means any of the following:

    (a) any file in Source Code Form that results from an addition to,
        deletion from, or modification of the contents of Covered
        Software; or

    (b) any new file in Source Code Form that contains any Covered
        Software.

1.11. "Patent Claims" of a Contributor
    means any patent claim(s), including without limitation, method,
    process, and apparatus claims, in any patent Licensable by such
    Contributor that would be infringed, but for the grant of the
    License, by the making, using, selling, offering for sale, having
    made, import, or transfer of either its Contributions or its
    Contributor Version.

1.12. "Secondary License"
    means either the GNU General Public License, Version 2.0, the GNU
    Lesser General Public License, Version 2.1, the GNU Affero General
    Public License, Version 3.0, or any later versions of those
    licenses.

1.13. "Source Code Form"
    means the form of the work preferred for making modifications.

1.14. "You" (or "Your")
    means an individual or a legal entity exercising rights under this
    License. For legal entities, "You" includes any entity that
    controls, is controlled by, or is under common control with You. For
    purposes of this definition, "control" means (a) the power, direct
    or indirect, to cause the direction or management of such entity,
    whether by contract or otherwise, or (b) ownership of more than
    fifty percent (50%) of the outstanding shares or beneficial
    ownership of such entity.

2. License Grants and Conditions
--------------------------------

2.1. Grants

Each Contributor hereby grants You a world-wide, royalty-free,
non-exclusive license:

(a) under intellectual property rights (other than patent or trademark)
    Licensable by such Contributor to use, reproduce, make available,
    modify, display, perform, distribute, and otherwise exploit its
    Contributions, either on an unmodified basis, with Modifications, or
    as part of a Larger Work; and

(b) under Patent Claims of such Contributor to make, use, sell, offer
    for sale, have made, import, and otherwise transfer either its
    Contributions or its Contributor Version.

2.2. Effective Date

The licenses granted in Section 2.1 with respect to any Contribution
become effective for each Contribution on the date the Contributor first
distributes such Contribution.

2.3. Limitations on Grant Scope

The licenses granted in this Section 2 are the only rights granted under
this License. No additional rights or licenses will be implied from the
distribution or licensing of Covered Software under this License.
Notwithstanding Section 2.1(b) above, no patent license is granted by a
Contributor:

(a) for any code that a Contributor has removed from Covered Software;
    or

(b) for infringements caused by: (i) Your and any other third party's
    modifications of Covered Software, or (ii) the combination of its
    Contributions with other software (except as part of its Contributor
    Version); or

(c) under Patent Claims infringed by Covered Software in the absence of
    its Contributions.

This License does not grant any rights in the trademarks, service marks,
or logos of any Contributor (except as may be necessary to comply with
the notice requirements in Section 3.4).

2.4. Subsequent Licenses

No Contributor makes additional grants as a result of Your choice to
distribute the Covered Software under a subsequent version of this
License (see Section 10.2) or under the terms of a Secondary License (if
permitted under the terms of Section 3.3).

2.5. Representation

Each Contributor represents that the Contributor believes its
Contributions are its original creation(s) or it has sufficient rights
to grant the rights to its Contributions conveyed by this License.

2.6. Fair Use

This License is not intended to limit any rights You have under
applicable copyright doctrines of fair use, fair dealing, or other
equivalents.

2.7. Conditions

Sections 3.1, 3.2, 3.3, and 3.4 are conditions of the licenses granted
in Section 2.1.

3. Responsibilities
-------------------

3.1. Distribution of Source Form

All distribution of Covered Software in Source Code Form, including any
Modifications that You create or to which You contribute, must be under
the terms of this License. You must inform recipients that the Source
Code Form of the Covered Software is governed by the terms of this
License, and how they can obtain a copy of this License. You may not
attempt to alter or restrict the recipients' rights in the Source Code
Form.

3.2. Distribution of Executable Form

If You distribute Covered Software in Executable Form then:

(a) such Covered Software must also be made available in Source Code
    Form, as described in Section 3.1, and You must inform recipients of
    the Executable Form how they can obtain a copy of such Source Code
    Form by reasonable means in a timely manner, at a charge no more
    than the cost of distribution to the recipient; and

(b) You may distribute such Executable Form under the terms of this
    License, or sublicense it under different terms, provided that the
    license for the Executable Form does not attempt to limit or alter
    the recipients' rights in the Source Code Form under this License.

3.3. Distribution of a Larger Work

You may create and distribute a Larger Work under terms of Your choice,
provided that You also comply with the requirements of this License for
the Covered Software. If the Larger Work is a combination of Covered
Software with a work governed by one or more Secondary Licenses, and the
Covered Software is not Incompatible With Secondary Licenses, this
License permits You to additionally distribute such Covered Software
under the terms of such Secondary License(s), so that the recipient of
the Larger Work may, at their option, further distribute the Covered
Software under the terms of either this License or such Secondary
License(s).

3.4. Notices

You may not remove or alter the substance of any license notices
(including copyright notices, patent notices, disclaimers of warranty,
or limitations of liability) contained within the Source Code Form of
the Covered Software, except that You may alter any license notices to
the extent required to remedy known factual inaccuracies.

3.5. Application of Additional Terms

You may choose to offer, and to charge a fee for, warranty, support,
indemnity or liability obligations to one or more recipients of Covered
Software. However, You may do so only on Your own behalf, and not on
behalf of any Contributor. You must make it absolutely clear that any
such warranty, support, indemnity, or liability obligation is offered by
You alone, and You hereby agree to indemnify every Contributor for any
liability incurred by such Contributor as a result of warranty, support,
indemnity or liability terms You offer. You may include additional
disclaimers of warranty and limitations of liability specific to any
jurisdiction.

4. Inability to Comply Due to Statute or Regulation
---------------------------------------------------

If it is impossible for You to comply with any of the terms of this
License with respect to some or all of the Covered Software due to
statute, judicial order, or regulation then You must: (a) comply with
the terms of this License to the maximum extent possible; and (b)
describe the limitations and the code they affect. Such description must
be placed in a text file included with all distributions of the Covered
Software under this License. Except to the extent prohibited by statute
or regulation, such description must be sufficiently detailed for a
recipient of ordinary skill to be able to understand it.

5. Termination
--------------

5.1. The rights granted under this License will terminate automatically
if You fail to comply with any of its terms. However, if You become
compliant, then the rights granted under this License from a particular
Contributor are reinstated (a) provisionally, unless and until such
Contributor explicitly and finally terminates Your grants, and (b) on an
ongoing basis, if such Contributor fails to notify You of the
non-compliance by some reasonable means prior to 60 days after You have
come back into compliance. Moreover, Your grants from a particular
Contributor are reinstated on an ongoing basis if such Contributor
notifies You of the non-compliance by some reasonable means, this is the
first time You have received notice of non-compliance with this License
from such Contributor, and You become compliant prior to 30 days after
Your receipt of the notice.

5.2. If You initiate litigation against any entity by asserting a patent
infringement claim (excluding declaratory judgment actions,
counter-claims, and cross-claims) alleging that a Contributor Version
directly or indirectly infringes any patent, then the rights granted to
You by any and all Contributors for the Covered Software under Section
2.1 of this License shall terminate.

5.3. In the event of termination under Sections 5.1 or 5.2 above, all
end user license agreements (excluding distributors and resellers) which
have been validly granted by You or Your distributors under this License
prior to termination shall survive termination.

************************************************************************
*                                                                      *
*  6. Disclaimer of Warranty                                           *
*  -------------------------                                           *
*                                                                      *
*  Covered Software is provided under this License on an "as is"       *
*  basis, without warranty of any kind, either expressed, implied, or  *
*  statutory, including, without limitation, warranties that the       *
*  Covered Software is free of defects, merchantable, fit for a        *
*  particular purpose or non-infringing. The entire risk as to the     *
*  quality and performance of the Covered Software is with You.        *
*  Should any Covered Software prove defective in any respect, You     *
*  (not any Contributor) assume the cost of any necessary servicing,   *
*  repair, or correction. This disclaimer of warranty constitutes an   *
*  essential part of this License. No use of any Covered Software is   *
*  authorized under this License except under this disclaimer.         *
*                                                                      *
************************************************************************

************************************************************************
*                                                                      *
*  7. Limitation of Liability                                          *
*  --------------------------                                          *
*                                                                      *
*  Under no circumstances and under no legal theory, whether tort      *
*  (including negligence), contract, or otherwise, shall any           *
*  Contributor, or anyone who distributes Covered Software as          *
*  permitted above, be liable to You for any direct, indirect,         *
*  special, incidental, or consequential damages of any character      *
*  including, without limitation, damages for lost profits, loss of    *
*  goodwill, work stoppage, computer failure or malfunction, or any    *
*  and all other commercial damages or losses, even if such party      *
*  shall have been informed of the possibility of such damages. This   *
*  limitation of liability shall not apply to liability for death or   *
*  personal injury resulting from such party's negligence to the       *
*  extent applicable law prohibits such limitation. Some               *
*  jurisdictions do not allow the exclusion or limitation of           *
*  incidental or consequential damages, so this exclusion and          *
*  limitation may not apply to You.                                    *
*                                                                      *
************************************************************************

8. Litigation
-------------

Any litigation relating to this License may be brought only in the
courts of a jurisdiction where the defendant maintains its principal
place of business and such litigation shall be governed by laws of that
jurisdiction, without reference to its conflict-of-law provisions.
Nothing in this Section shall prevent a party's ability to bring
cross-claims or counter-claims.

9. Miscellaneous
----------------

This License represents the complete agreement concerning the subject
matter hereof. If any provision of this License is held to be
unenforceable, such provision shall be reformed only to the extent
necessary to make it enforceable. Any law or regulation which provides
that the language of a contract shall be construed against the drafter
shall not be used to construe this License against a Contributor.

10. Versions of the License
---------------------------

10.1. New Versions

Mozilla Foundation is the license steward. Except as provided in Section
10.3, no one other than the license steward has the right to modify or
publish new versions of this License. Each version will be given a
distinguishing version number.

10.2. Effect of New Versions

You may distribute the Covered Software under the terms of the version
of the License under which You originally received the Covered Software,
or under the terms of any subsequent version published by the license
steward.

10.3. Modified Versions

If you create software not governed by this License, and you want to
create a new license for such software, you may create and use a
modified version of this License if you rename the license and remove
any references to the name of the license steward (except to note that
such modified license differs from this License).

10.4. Distributing Source Code Form that is Incompatible With Secondary
Licenses

If You choose to distribute Source Code Form that is Incompatible With
Secondary Licenses under the terms of this version of the License, the
notice described in Exhibit B of this License must be attached.

Exhibit A - Source Code Form License Notice
-------------------------------------------

  This Source Code Form is subject to the terms of the Mozilla Public
  License, v. 2.0. If a copy of the MPL was not distributed with this
  file, You can obtain one at http://mozilla.org/MPL/2.0/.

If it is not possible or desirable to put the notice in a particular
file, then You may include the notice in a location (such as a LICENSE
file in a relevant directory) where a recipient would be likely to look
for such a notice.

You may add additional accurate notices of copyright ownership.

Exhibit B - "Incompatible With Secondary Licenses" Notice
---------------------------------------------------------

  This Source Code Form is "Incompatible With Secondary Licenses", as
  defined by the Mozilla Public License, v. 2.0.
```
