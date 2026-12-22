// Package fuzzpipeline holds harness-level fuzz targets that run whole
// documents through html parsing, style, layout and paint headlessly, to
// catch blowups that only appear when packages are combined. It has no
// non-test code.
package fuzzpipeline
