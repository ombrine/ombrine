package all

import (
	_ "browser/platform/v4l2m2m" // V4L2 stateful memory-to-memory codecs
	_ "browser/platform/vaapi"   // VA-API through the system libva (stub with -tags novaapi)
)
