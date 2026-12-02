package main

// Local-network discovery with mDNS/DNS-SD (Bonjour), which macOS and
// Windows 10+ both support natively and which works between them.
//
// Each app advertises "_wifitransfer._tcp.local." with its pairing port and a
// TXT record carrying its device ID, name and platform. Browsing results are
// only hints: a device is listed after it proves that ID in a TLS handshake
// (p2p.candidate). The instance name includes the device ID, so two computers
// with the same name never collide.

import (
	"context"
	"fmt"
	"log"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/libp2p/zeroconf/v2"
)

const mdnsService = "_wifitransfer._tcp"

func (p *p2p) setDisc(state, msg string) {
	p.mu.Lock()
	p.discState, p.discErr = state, msg
	p.mu.Unlock()
}

func (p *p2p) txt() []string {
	return []string{"id=" + p.id.ID, "name=" + p.name, "os=" + p.osName, "v=" + appVersion, "proto=1"}
}

func (p *p2p) sleep(d time.Duration) bool {
	select {
	case <-p.done:
		return false
	case <-p.refreshCh:
		return true
	case <-time.After(d):
		return true
	}
}

// runDiscovery advertises this computer and browses for others, restarting
// when the network changes or the user clicks Refresh.
func (p *p2p) runDiscovery() {
	for {
		select {
		case <-p.done:
			return
		default:
		}
		ips := lanIPs()
		if len(ips) == 0 {
			p.setDisc("unavailable", "This computer isn't connected to a local network.")
			if !p.sleep(5 * time.Second) {
				return
			}
			continue
		}
		srv, err := zeroconf.Register("WiFi Transfer "+p.id.ID[:12], mdnsService, "local.", p.port, p.txt(), nil, zeroconf.TTL(120))
		if err != nil {
			log.Printf("mDNS advertise failed: %v", err)
			p.setDisc("unavailable", "Local network discovery couldn't start ("+err.Error()+").")
			if !p.sleep(15 * time.Second) {
				return
			}
			continue
		}
		p.setDisc("searching", "")
		stop := p.browse(ips)
		srv.Shutdown() // sends a goodbye so others drop this entry
		if stop {
			return
		}
	}
}

// browse runs one browsing pass. It returns true when the app is closing.
func (p *p2p) browse(ips []string) bool {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entries := make(chan *zeroconf.ServiceEntry, 32)
	errc := make(chan error, 1)
	go func() { errc <- zeroconf.Browse(ctx, mdnsService, "local.", entries) }()
	defer func() {
		cancel()
		go func() {
			for range entries { // let the browser finish and close the channel
			}
		}()
	}()
	ready := time.After(5 * time.Second)
	netCheck := time.NewTicker(10 * time.Second)
	defer netCheck.Stop()
	for {
		select {
		case <-p.done:
			return true
		case <-p.refreshCh:
			return false
		case <-ready:
			p.mu.Lock()
			if p.discState == "searching" {
				p.discState = "ready"
			}
			p.mu.Unlock()
		case <-netCheck.C:
			if now := lanIPs(); !slices.Equal(now, ips) {
				log.Printf("Network changed (%v -> %v): restarting discovery", ips, now)
				return false
			}
		case err := <-errc:
			if ctx.Err() == nil {
				msg := "stopped"
				if err != nil {
					msg = err.Error()
				}
				log.Printf("mDNS browse failed: %s", msg)
				p.setDisc("unavailable", "Local network discovery stopped ("+msg+").")
				p.sleep(15 * time.Second)
			}
			entries = nil // closed by the browser
			return false
		case e, ok := <-entries:
			if !ok {
				entries = nil
				continue
			}
			p.fromMDNS(e)
		}
	}
}

func (p *p2p) fromMDNS(e *zeroconf.ServiceEntry) {
	var id string
	for _, t := range e.Text {
		if v, ok := strings.CutPrefix(t, "id="); ok {
			id = strings.ToLower(v)
		}
	}
	if !isHex(id, 64) || id == p.id.ID || e.Port <= 0 {
		return
	}
	var addrs []string
	for _, ip := range e.AddrIPv4 {
		if ip.IsLoopback() || ip.IsUnspecified() {
			continue
		}
		addrs = append(addrs, net.JoinHostPort(ip.String(), fmt.Sprint(e.Port)))
	}
	p.candidate(id, addrs)
}
