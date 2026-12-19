// Package chaoxing 实现超星学习通原生 HTTP 协议客户端、分步任务点执行器与跨生态统一内核。
//
// 能力开关按登录、只读、执行与测验提交正交控制且默认关闭；
// 底层支持可插拔 HTTPTransport（内置加固客户端含 Android 14+ 根证书支持，也可直接桥接 OkHttp 等宿主网络栈）、
// 显式 Session Cookie 轮换回传、可序列化音视频分步断点执行以及纯离线协议原语。
package chaoxing
