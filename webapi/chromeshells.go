package webapi

// Interfaces Chromium 156 exposes whose objects never exist in this
// browser (see ifaceShell in chromeapis.go): WebGPU's objects, reachable
// only from an adapter, which requestAdapter() never returns here, and
// the device objects of WebHID, WebUSB and Web Serial, reachable only
// through a permission this browser never grants. Member lists and order
// as measured in Chromium 156 on Linux. The constructible WebGPU and
// device interfaces (GPUValidationError, USBConnectionEvent, ...) are
// not exposed yet (webapi/TODO.md).

// Stub: interfaces without instances, as Chromium without a WebGPU adapter
// or granted devices: no object of theirs is ever returned. A real
// implementation comes with WebGPU and device access; see webapi/TODO.md.
var gpuShells = []ifaceShell{
	{name: "GPUAdapter", parent: "", members: "features:g limits:g info:g requestDevice:p0"},
	{name: "GPUAdapterInfo", parent: "", members: "vendor:g architecture:g device:g description:g subgroupMinSize:g subgroupMaxSize:g isFallbackAdapter:g"},
	{name: "GPUBindGroup", parent: "", members: "label:a"},
	{name: "GPUBindGroupLayout", parent: "", members: "label:a"},
	{name: "GPUBuffer", parent: "", members: "size:g usage:g mapState:g label:a destroy:m0 getMappedRange:m0 mapAsync:p1 unmap:m0"},
	{name: "GPUBufferUsage", ns: true, members: "MAP_READ=1 MAP_WRITE=2 COPY_SRC=4 COPY_DST=8 INDEX=16 VERTEX=32 UNIFORM=64 STORAGE=128 INDIRECT=256 QUERY_RESOLVE=512"},
	{name: "GPUCanvasContext", parent: "", members: "canvas:g configure:m1 getConfiguration:m0 getCurrentTexture:m0 unconfigure:m0"},
	{name: "GPUColorWrite", ns: true, members: "RED=1 GREEN=2 BLUE=4 ALPHA=8 ALL=15"},
	{name: "GPUCommandBuffer", parent: "", members: "label:a"},
	{name: "GPUCommandEncoder", parent: "", members: "label:a beginComputePass:m0 beginRenderPass:m1 copyBufferToTexture:m3 copyTextureToBuffer:m3 copyTextureToTexture:m3 finish:m0 insertDebugMarker:m1 pushDebugGroup:m1 clearBuffer:m1 copyBufferToBuffer:m2 popDebugGroup:m0 resolveQuerySet:m5"},
	{name: "GPUCompilationInfo", parent: "", members: "messages:g"},
	{name: "GPUCompilationMessage", parent: "", members: "message:g type:g lineNum:g linePos:g offset:g length:g"},
	{name: "GPUComputePassEncoder", parent: "", members: "label:a insertDebugMarker:m1 pushDebugGroup:m1 setImmediates:m2 dispatchWorkgroups:m1 dispatchWorkgroupsIndirect:m2 end:m0 popDebugGroup:m0 setBindGroup:m2 setPipeline:m1 writeTimestamp:m2"},
	{name: "GPUComputePipeline", parent: "", members: "label:a getBindGroupLayout:m1"},
	{name: "GPUDevice", parent: "EventTarget", members: "features:g limits:g adapterInfo:g lost:G queue:g onuncapturederror:h label:a createBindGroup:m1 createBindGroupLayout:m1 createBuffer:m1 createCommandEncoder:m0 createComputePipeline:m1 createComputePipelineAsync:p1 createPipelineLayout:m1 createQuerySet:m1 createRenderBundleEncoder:m1 createRenderPipeline:m1 createRenderPipelineAsync:p1 createSampler:m0 createShaderModule:m1 createTexture:m1 destroy:m0 importExternalTexture:m1 popErrorScope:p0 pushErrorScope:m1"},
	{name: "GPUDeviceLostInfo", parent: "", members: "reason:g message:g"},
	{name: "GPUError", parent: "", members: "message:g"},
	{name: "GPUExternalTexture", parent: "", members: "label:a"},
	{name: "GPUMapMode", ns: true, members: "READ=1 WRITE=2"},
	{name: "GPUPipelineLayout", parent: "", members: "label:a"},
	{name: "GPUQuerySet", parent: "", members: "type:g count:g label:a destroy:m0"},
	{name: "GPUQueue", parent: "", members: "label:a copyExternalImageToTexture:m3 onSubmittedWorkDone:p0 submit:m1 writeBuffer:m3 writeTexture:m4"},
	{name: "GPURenderBundle", parent: "", members: "label:a"},
	{name: "GPURenderBundleEncoder", parent: "", members: "label:a finish:m0 insertDebugMarker:m1 pushDebugGroup:m1 setImmediates:m2 setIndexBuffer:m2 draw:m1 drawIndexed:m1 drawIndexedIndirect:m2 drawIndirect:m2 popDebugGroup:m0 setBindGroup:m2 setPipeline:m1 setVertexBuffer:m2"},
	{name: "GPURenderPassEncoder", parent: "", members: "label:a executeBundles:m1 insertDebugMarker:m1 pushDebugGroup:m1 setBlendConstant:m1 setImmediates:m2 setIndexBuffer:m2 beginOcclusionQuery:m1 draw:m1 drawIndexed:m1 drawIndexedIndirect:m2 drawIndirect:m2 end:m0 endOcclusionQuery:m0 popDebugGroup:m0 setBindGroup:m2 setPipeline:m1 setScissorRect:m4 setStencilReference:m1 setVertexBuffer:m2 setViewport:m6 writeTimestamp:m2"},
	{name: "GPURenderPipeline", parent: "", members: "label:a getBindGroupLayout:m1"},
	{name: "GPUSampler", parent: "", members: "label:a"},
	{name: "GPUShaderModule", parent: "", members: "label:a getCompilationInfo:p0"},
	{name: "GPUShaderStage", ns: true, members: "VERTEX=1 FRAGMENT=2 COMPUTE=4"},
	{name: "GPUSupportedFeatures", parent: "", members: "size:g entries:m0 forEach:m1 has:m1 keys:m0 values:m0 @@iterator:ivalues"},
	{name: "GPUSupportedLimits", parent: "", members: "maxTextureDimension1D:g maxTextureDimension2D:g maxTextureDimension3D:g maxTextureArrayLayers:g maxBindGroups:g maxBindGroupsPlusVertexBuffers:g maxBindingsPerBindGroup:g maxDynamicUniformBuffersPerPipelineLayout:g maxDynamicStorageBuffersPerPipelineLayout:g maxSampledTexturesPerShaderStage:g maxSamplersPerShaderStage:g maxStorageBuffersPerShaderStage:g maxStorageTexturesPerShaderStage:g maxUniformBuffersPerShaderStage:g maxUniformBufferBindingSize:g maxStorageBufferBindingSize:g minUniformBufferOffsetAlignment:g minStorageBufferOffsetAlignment:g maxVertexBuffers:g maxBufferSize:g maxVertexAttributes:g maxVertexBufferArrayStride:g maxInterStageShaderVariables:g maxColorAttachments:g maxColorAttachmentBytesPerSample:g maxComputeWorkgroupStorageSize:g maxComputeInvocationsPerWorkgroup:g maxComputeWorkgroupSizeX:g maxComputeWorkgroupSizeY:g maxComputeWorkgroupSizeZ:g maxComputeWorkgroupsPerDimension:g maxImmediateSize:g maxStorageBuffersInFragmentStage:g maxStorageTexturesInFragmentStage:g maxStorageBuffersInVertexStage:g maxStorageTexturesInVertexStage:g"},
	{name: "GPUTexture", parent: "", members: "width:g height:g depthOrArrayLayers:g mipLevelCount:g sampleCount:g dimension:g format:g usage:g textureBindingViewDimension:g label:a createView:m0 destroy:m0"},
	{name: "GPUTextureUsage", ns: true, members: "COPY_SRC=1 COPY_DST=2 TEXTURE_BINDING=4 STORAGE_BINDING=8 RENDER_ATTACHMENT=16 TRANSIENT_ATTACHMENT=32"},
	{name: "GPUTextureView", parent: "", members: "label:a"},
}

var deviceShells = []ifaceShell{
	{name: "HIDDevice", parent: "EventTarget", members: "oninputreport:h opened:g vendorId:g productId:g productName:g collections:g close:p0 forget:p0 open:p0 receiveFeatureReport:p1 sendFeatureReport:p2 sendReport:p2"},
	{name: "HIDInputReportEvent", parent: "Event", members: "device:g reportId:g data:g"},
	{name: "SerialPort", parent: "EventTarget", members: "onconnect:h ondisconnect:h readable:g writable:g close:p0 forget:p0 getInfo:m0 getSignals:p0 open:p1 setSignals:p0 connected:g"},
	{name: "USBDevice", parent: "", members: "usbVersionMajor:g usbVersionMinor:g usbVersionSubminor:g deviceClass:g deviceSubclass:g deviceProtocol:g vendorId:g productId:g deviceVersionMajor:g deviceVersionMinor:g deviceVersionSubminor:g manufacturerName:g productName:g serialNumber:g configuration:g configurations:g opened:g claimInterface:p1 clearHalt:p2 close:p0 controlTransferIn:p2 controlTransferOut:p1 forget:p0 isochronousTransferIn:p2 isochronousTransferOut:p3 open:p0 releaseInterface:p1 reset:p0 selectAlternateInterface:p2 selectConfiguration:p1 transferIn:p2 transferOut:p2"},
}
