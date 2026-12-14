package main

import (
	"net"
	"net/http"
	"sync"
	"sync/atomic"
)

// activeConnCounter 统计主端点处于 New / Active 状态（已建立且有在途请求，或刚
// 建立）的连接数，只服务停机排空预算用尽的 WARN 事件（T355），不参与请求路径。
// 标准库对同一条连接的全部状态回调传同一个 net.Conn 实例，据此按连接去重：
// 连接首次进入 New / Active 时加一，回到 Idle、被 Hijack 或关闭时减一。连接经
// idle 后关闭、响应后直接关连（Connection: close）、被 Hijack 三条路径都恰好抵消，
// 读数即仍在途的连接数。
type activeConnCounter struct {
	conns sync.Map // key: net.Conn，value: struct{}
	count atomic.Int64
}

func (c *activeConnCounter) setState(conn net.Conn, state http.ConnState) {
	switch state {
	case http.StateNew, http.StateActive:
		if _, loaded := c.conns.LoadOrStore(conn, struct{}{}); !loaded {
			c.count.Add(1)
		}
	default:
		if _, loaded := c.conns.LoadAndDelete(conn); loaded {
			c.count.Add(-1)
		}
	}
}

func (c *activeConnCounter) load() int64 {
	return c.count.Load()
}
