// Package jsmath implements the Math functions of package js so that
// their results match Chromium on Linux bit for bit, on every platform
// and architecture.
//
// Sin, Cos, Tan, Atan, Atan2, Asin, Acos and Cbrt are correctly rounded
// (double-double fast paths with a math/big fallback, cr.go); Exp, Log,
// Log2 and Pow follow the Arm optimized-routines algorithms glibc uses
// (arm.go); the hyperbolic functions, Expm1, Log1p and Log10 follow
// Sun's fdlibm 5.3 (fdlibm.go); Hypot uses V8's algorithm.
// Products feeding an addition are rounded explicitly so Go's FMA fusion
// cannot change results. The third-party notices are in
// THIRD_PARTY_NOTICES.md.
package jsmath
