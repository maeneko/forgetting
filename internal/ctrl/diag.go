package ctrl

// GET /api/diag — диагностика сервера для панели: ядро, модуль, DKMS, ABI, каналы,
// адреса, handshake/transfer, DNS, MTU, публичный IP, проверки TCP/UDP. Приватных
// ключей и прочих секретов здесь нет и быть не может: ответ уходит и на ноды.

import (
	"os"
	"strconv"
	"strings"
)

func (s *Server) diag() ob {
	kernel := strings.TrimSpace(runCmd("uname", "-r").Stdout)
	module, tools := readVersions()
	diskModule := firstLine(runShell("modinfo -F version amneziawg"))
	abi := firstLine(runShell("modinfo -F vermagic amneziawg"))
	dkms := []string{}
	if out, err := runShell("dkms status"); err == nil {
		for _, line := range strings.Split(out, "\n") {
			if strings.Contains(strings.ToLower(line), "amneziawg") {
				dkms = append(dkms, strings.TrimSpace(line))
			}
		}
	}
	hostname, _ := os.Hostname()
	cfg := s.cfg()

	slots := []any{}
	for _, name := range s.slotNames() {
		sl, ok := s.slotByName(name)
		if !ok {
			continue
		}
		st := s.interfaceStatusFor(name)
		stats := map[string]peerStat{}
		if st.Up {
			stats = s.getPeersDataFor(name)
		}
		online := 0
		var rx, tx, handshake float64
		for _, ps := range stats {
			if ps.Online {
				online++
			}
			rx += orZero(ps.Rx)
			tx += orZero(ps.Tx)
			if ps.LastHandshake > handshake {
				handshake = ps.LastHandshake
			}
		}
		pub, _ := s.serverPublicKeyFor(name)
		addr := readIfaceAddress(s.confPathFor(name))
		if addr == "" {
			addr = sl.Subnet + ".0.1/16"
		}
		port := s.listenPortFor(name)
		slots = append(slots, ob{
			{"name", sl.Name}, {"kind", sl.Kind}, {"iface", s.ifaceFor(name)}, {"state", sl.State},
			{"up", st.Up}, {"address", addr}, {"subnet", sl.Subnet}, {"listen_port", port},
			{"public_key", pub}, {"peers", st.Peers}, {"online", online},
			{"handshake", handshake}, {"rx_bytes", rx}, {"tx_bytes", tx},
			{"udp_listen", udpListening(port)},
		})
	}

	return ob{
		{"kernel", kernel}, {"module", module}, {"module_disk", diskModule}, {"tools", tools},
		{"dkms", dkms}, {"abi", abi}, {"hostname", hostname},
		{"public_ip", cfg.ServerIP}, {"dns", []string{cfg.DNS1, cfg.DNS2}}, {"mtu", cfg.MTU},
		{"gen", cfg.Gen}, {"slots", slots},
		{"tcp", ob{{"ctrl_listen", tcpListening(s.port)}}},
	}
}

func firstLine(out string, _ error) string {
	line := strings.SplitN(strings.TrimSpace(out), "\n", 2)[0]
	return strings.TrimSpace(line)
}

func portListening(args []string, port int) bool {
	out := runCmd(args[0], args[1:]...)
	if !out.ok() {
		return false
	}
	needle := ":" + strconv.Itoa(port)
	for _, line := range strings.Split(out.Stdout, "\n") {
		f := strings.Fields(line)
		for _, col := range f {
			if strings.HasSuffix(col, needle) || strings.Contains(col, needle+":") {
				return true
			}
		}
	}
	return false
}

func udpListening(port int) bool { return port > 0 && portListening([]string{"ss", "-lun"}, port) }
func tcpListening(port int) bool { return port > 0 && portListening([]string{"ss", "-ltn"}, port) }
