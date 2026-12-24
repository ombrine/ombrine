# platform/gpu/gles TODO

- Readback: OpReadPixels/OpPresent use synchronous glReadPixels. A PBO
  ring (read into a pixel pack buffer, map one frame later) would overlap
  the copy with the next frame (prototype: 1.58 -> 1.34 ms at 1080p).
- Pixel buffer objects: the protocol has no "readPixels into a buffer" or
  "texImage from a buffer" ops; the executor unbinds PIXEL_PACK/UNPACK
  around its client-memory transfers. WebGL 2 PBO paths need new ops in
  platform/gpu/proto (ask gpu-lead).
- Compressed textures: no upload ops in the protocol; TexStorage with a
  compressed internal format is refused (StatusBadValue).
- CopyTexImage2D/CopyTexSubImage* outside the read framebuffer: GL leaves
  those texels undefined; WebGL wants zeros. The mirror must clip and
  zero the outside region (or ask for a helper-side fix).
- GL errors are attributed to OpReply (FailedOp) except in TestMode, which
  checks glGetError after every command.
