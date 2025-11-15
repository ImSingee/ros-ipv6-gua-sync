package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"

	routeros "github.com/go-routeros/routeros/v3"
)

type Config struct {
	InterfaceName   string
	RosAddr         string
	RosUsername     string
	RosPassword     string
	AddressListName string
	Interval        time.Duration
}

type rosAddressListEntry struct {
	ID      string
	Address string
}

type ifaceIPv6Address struct {
	Value string
	IsGUA bool
}

type syncState struct {
	ifaceAddrs []ifaceIPv6Address
}

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)

	var (
		ifaceName = flag.String("interface", "", "local interface name to watch (required)")
		rosAddr   = flag.String("ros-addr", "", "RouterOS address, e.g. 192.168.88.1:8728 (required)")
		rosUser   = flag.String("ros-username", "", "RouterOS username (required)")
		rosPass   = flag.String("ros-password", "", "RouterOS password (required)")
		listName  = flag.String("ros-address-list-name", "", "RouterOS IPv6 firewall address-list name (required)")
		interval  = flag.Duration("interval", time.Minute, "sync interval, e.g. 1m, 30s")
	)

	flag.Parse()

	missing := false
	if *ifaceName == "" {
		log.Println("missing --interface")
		missing = true
	}
	if *rosAddr == "" {
		log.Println("missing --ros-addr")
		missing = true
	}
	if *rosUser == "" {
		log.Println("missing --ros-username")
		missing = true
	}
	if *rosPass == "" {
		log.Println("missing --ros-password")
		missing = true
	}
	if *listName == "" {
		log.Println("missing --ros-address-list-name")
		missing = true
	}
	if missing {
		flag.Usage()
		os.Exit(2)
	}

	cfg := Config{
		InterfaceName:   *ifaceName,
		RosAddr:         normalizeRosAddr(*rosAddr),
		RosUsername:     *rosUser,
		RosPassword:     *rosPass,
		AddressListName: *listName,
		Interval:        *interval,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var client *routeros.Client
	state := &syncState{}
	defer func() {
		if client != nil {
			_ = client.Close()
		}
	}()

	log.Printf("starting ipv6 GUA sync: iface=%s ros=%s list=%s interval=%s",
		cfg.InterfaceName, cfg.RosAddr, cfg.AddressListName, cfg.Interval)

	for {
		select {
		case <-ctx.Done():
			log.Println("shutting down")
			return
		default:
		}

		if err := syncOnce(&client, cfg, state); err != nil {
			log.Printf("sync error: %v", err)
		}

		select {
		case <-ctx.Done():
			log.Println("shutting down")
			return
		case <-time.After(cfg.Interval):
		}
	}
}

// normalizeRosAddr appends default API port 8728 if no port is present.
func normalizeRosAddr(addr string) string {
	if addr == "" {
		return addr
	}
	if _, _, err := net.SplitHostPort(addr); err == nil {
		return addr
	}
	return net.JoinHostPort(addr, "8728")
}

func dialROS(cfg Config) (*routeros.Client, error) {
	log.Printf("connecting to RouterOS API at %s ...", cfg.RosAddr)
	c, err := routeros.DialTimeout(cfg.RosAddr, cfg.RosUsername, cfg.RosPassword, 5*time.Second)
	if err != nil {
		return nil, err
	}
	log.Printf("connected to RouterOS API at %s", cfg.RosAddr)
	return c, nil
}

func syncOnce(client **routeros.Client, cfg Config, state *syncState) error {
	if *client == nil {
		c, err := dialROS(cfg)
		if err != nil {
			return fmt.Errorf("dial RouterOS: %w", err)
		}
		*client = c
	}

	localAddrs, ifaceAddrs, err := getLocalIPv6GUAs(cfg.InterfaceName)
	if err != nil {
		return fmt.Errorf("get local IPv6 addresses: %w", err)
	}
	ifaceChanged, normalized := state.updateIfaceAddrs(ifaceAddrs)
	if ifaceChanged {
		logInterfaceIPv6Addresses(cfg.InterfaceName, normalized)
	}

	entries, err := getROSAddressListEntries(*client, cfg.AddressListName)
	if err != nil {
		log.Printf("error fetching address-list from RouterOS: %v, attempting reconnect", err)
		(*client).Close()
		*client = nil

		c, derr := dialROS(cfg)
		if derr != nil {
			return fmt.Errorf("reconnect to RouterOS failed: %v (original error: %w)", derr, err)
		}
		*client = c

		entries, err = getROSAddressListEntries(*client, cfg.AddressListName)
		if err != nil {
			return fmt.Errorf("fetch address-list after reconnect: %w", err)
		}
	}

	toAdd := make([]string, 0)
	toRemove := make([]rosAddressListEntry, 0)

	for addr := range localAddrs {
		if _, exists := entries[addr]; !exists {
			toAdd = append(toAdd, addr)
		}
	}
	for addr, entry := range entries {
		if _, exists := localAddrs[addr]; !exists {
			toRemove = append(toRemove, entry)
		}
	}

	toAddSuccess := make([]string, 0, len(toAdd))
	for _, addr := range toAdd {
		if err := addAddressListEntry(*client, cfg.AddressListName, addr); err != nil {
			log.Printf("failed to add %s: %v", addr, err)
		} else {
			log.Printf("added %s", addr)
			toAddSuccess = append(toAddSuccess, addr)
		}
	}

	toRemoveSuccess := make([]string, 0, len(toRemove))
	for _, entry := range toRemove {
		if err := removeAddressListEntry(*client, entry.ID); err != nil {
			log.Printf("failed to remove %s (.id=%s): %v", entry.Address, entry.ID, err)
		} else {
			log.Printf("removed %s (.id=%s)", entry.Address, entry.ID)
			toRemoveSuccess = append(toRemoveSuccess, entry.Address)
		}
	}

	logAddressChanges(toAddSuccess, toRemoveSuccess)

	if ifaceChanged || len(toAdd) > 0 || len(toRemove) > 0 {
		log.Printf("sync complete: local=%d, router(before)=%d, added=%d, removed=%d",
			len(localAddrs), len(entries), len(toAdd), len(toRemove))
	}

	return nil
}

func logInterfaceIPv6Addresses(ifaceName string, addrs []ifaceIPv6Address) {
	if len(addrs) == 0 {
		log.Printf("interface %s IPv6 addresses: (none)", ifaceName)
		return
	}
	sort.Slice(addrs, func(i, j int) bool {
		return addrs[i].Value < addrs[j].Value
	})
	log.Printf("interface %s IPv6 addresses:", ifaceName)
	for _, addr := range addrs {
		suffix := ""
		if addr.IsGUA {
			suffix = " (GUA)"
		}
		log.Printf("  %s%s", addr.Value, suffix)
	}
}

func (s *syncState) updateIfaceAddrs(addrs []ifaceIPv6Address) (bool, []ifaceIPv6Address) {
	normalized := normalizeIfaceIPv6Addresses(addrs)
	if s != nil && ifaceIPv6AddressesEqual(normalized, s.ifaceAddrs) {
		return false, normalized
	}
	if s != nil {
		s.ifaceAddrs = cloneIfaceIPv6Addresses(normalized)
	}
	return true, normalized
}

func normalizeIfaceIPv6Addresses(addrs []ifaceIPv6Address) []ifaceIPv6Address {
	normalized := make([]ifaceIPv6Address, len(addrs))
	copy(normalized, addrs)
	sort.Slice(normalized, func(i, j int) bool {
		if normalized[i].Value == normalized[j].Value {
			return normalized[i].IsGUA && !normalized[j].IsGUA
		}
		return normalized[i].Value < normalized[j].Value
	})
	return normalized
}

func ifaceIPv6AddressesEqual(a, b []ifaceIPv6Address) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Value != b[i].Value || a[i].IsGUA != b[i].IsGUA {
			return false
		}
	}
	return true
}

func cloneIfaceIPv6Addresses(addrs []ifaceIPv6Address) []ifaceIPv6Address {
	clone := make([]ifaceIPv6Address, len(addrs))
	copy(clone, addrs)
	return clone
}

func logAddressChanges(added, removed []string) {
	if len(added) > 0 {
		sort.Strings(added)
		prefixed := make([]string, len(added))
		for i, addr := range added {
			prefixed[i] = "+" + addr
		}
		log.Printf("addresses added this sync: %s", strings.Join(prefixed, ", "))
	}
	if len(removed) > 0 {
		sort.Strings(removed)
		prefixed := make([]string, len(removed))
		for i, addr := range removed {
			prefixed[i] = "-" + addr
		}
		log.Printf("addresses removed this sync: %s", strings.Join(prefixed, ", "))
	}
}

// getLocalIPv6GUAs returns a set of IPv6 GUA addresses on iface, in "ip/128" form,
// plus all IPv6 addresses for logging purposes.
func getLocalIPv6GUAs(ifaceName string) (map[string]struct{}, []ifaceIPv6Address, error) {
	iface, err := net.InterfaceByName(ifaceName)
	if err != nil {
		return nil, nil, fmt.Errorf("InterfaceByName: %w", err)
	}

	addrs, err := iface.Addrs()
	if err != nil {
		return nil, nil, fmt.Errorf("Interface.Addrs: %w", err)
	}

	result := make(map[string]struct{})
	all := make([]ifaceIPv6Address, 0)

	for _, a := range addrs {
		ipNet, ok := a.(*net.IPNet)
		if !ok || ipNet.IP == nil {
			continue
		}

		ip := ipNet.IP
		if ip.To4() != nil {
			continue
		}

		isGUA := isIPv6GUA(ip)
		if isGUA {
			host := ip.String()
			addrStr := fmt.Sprintf("%s/128", host)
			result[addrStr] = struct{}{}
		}

		all = append(all, ifaceIPv6Address{
			Value: ipNet.String(),
			IsGUA: isGUA,
		})
	}

	return result, all, nil
}

// isIPv6GUA 判断是否是 IPv6 Global Unicast（2000::/3），排除 loopback/link-local/ULA 等。
func isIPv6GUA(ip net.IP) bool {
	ip = ip.To16()
	if ip == nil {
		return false
	}
	if ip.To4() != nil {
		return false
	}
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	// 排除 ULA: fc00::/7 (0xfc / 0xfd)
	if ip[0]&0xfe == 0xfc {
		return false
	}
	// 当前全球单播通常在 2000::/3（001xxxxx）:contentReference[oaicite:2]{index=2}
	if ip[0]&0xe0 == 0x20 {
		return true
	}
	return false
}

func getROSAddressListEntries(c *routeros.Client, listName string) (map[string]rosAddressListEntry, error) {
	// 使用 .proplist 限制返回字段，只拿 .id 和 address，减少流量。:contentReference[oaicite:3]{index=3}
	reply, err := c.Run(
		"/ipv6/firewall/address-list/print",
		fmt.Sprintf("?list=%s", listName),
		"=.proplist=.id,address",
	)
	if err != nil {
		return nil, err
	}

	result := make(map[string]rosAddressListEntry)
	if reply == nil {
		return result, nil
	}

	for _, sen := range reply.Re {
		addr := sen.Map["address"]
		id := sen.Map[".id"]
		if addr == "" || id == "" {
			continue
		}
		result[addr] = rosAddressListEntry{
			ID:      id,
			Address: addr,
		}
	}

	return result, nil
}

func addAddressListEntry(c *routeros.Client, listName, address string) error {
	_, err := c.Run(
		"/ipv6/firewall/address-list/add",
		"=list="+listName,
		"=address="+address,
	)
	return err
}

func removeAddressListEntry(c *routeros.Client, id string) error {
	_, err := c.Run(
		"/ipv6/firewall/address-list/remove",
		"=.id="+id,
	)
	return err
}
