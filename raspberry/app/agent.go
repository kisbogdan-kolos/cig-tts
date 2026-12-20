package main

import (
	"log"
	"strings"

	"github.com/godbus/dbus/v5"
)

const (
	agentPath = "/com/pispeaker/agent"
	bluezDest = "org.bluez"
)

type btAgent struct {
	conn *dbus.Conn
}

func (a *btAgent) trustDevice(device dbus.ObjectPath) {
	obj := a.conn.Object(bluezDest, device)
	call := obj.Call("org.freedesktop.DBus.Properties.Set", 0,
		"org.bluez.Device1", "Trusted", dbus.MakeVariant(true))
	if call.Err != nil {
		log.Printf("BT agent: failed to trust %s: %v", device, call.Err)
	} else {
		log.Printf("BT agent: trusted %s", device)
	}
}

func (a *btAgent) Release() *dbus.Error {
	return nil
}

func (a *btAgent) RequestPinCode(device dbus.ObjectPath) (string, *dbus.Error) {
	a.trustDevice(device)
	return "0000", nil
}

func (a *btAgent) DisplayPinCode(device dbus.ObjectPath, pincode string) *dbus.Error {
	return nil
}

func (a *btAgent) RequestPasskey(device dbus.ObjectPath) (uint32, *dbus.Error) {
	a.trustDevice(device)
	return 0, nil
}

func (a *btAgent) DisplayPasskey(device dbus.ObjectPath, passkey uint32, entered uint16) *dbus.Error {
	return nil
}

func (a *btAgent) RequestConfirmation(device dbus.ObjectPath, passkey uint32) *dbus.Error {
	log.Printf("BT agent: auto-confirming pairing for %s (passkey %06d)", device, passkey)
	a.trustDevice(device)
	return nil
}

func (a *btAgent) RequestAuthorization(device dbus.ObjectPath) *dbus.Error {
	log.Printf("BT agent: auto-authorizing %s", device)
	a.trustDevice(device)
	return nil
}

func (a *btAgent) AuthorizeService(device dbus.ObjectPath, uuid string) *dbus.Error {
	log.Printf("BT agent: authorizing service %s for %s", uuid, device)
	a.trustDevice(device)
	return nil
}

func (a *btAgent) Cancel() *dbus.Error {
	return nil
}

func lookupDeviceName(conn *dbus.Conn, path dbus.ObjectPath) string {
	obj := conn.Object(bluezDest, path)
	for _, prop := range []string{"Alias", "Name"} {
		var name string
		err := obj.Call("org.freedesktop.DBus.Properties.Get", 0, "org.bluez.Device1", prop).Store(&name)
		if err == nil && strings.TrimSpace(name) != "" {
			return strings.TrimSpace(name)
		}
	}
	return ""
}

func monitorBTConnections(conn *dbus.Conn, sigCh <-chan *dbus.Signal) {
	deviceNames := make(map[dbus.ObjectPath]string)
	deviceConn := make(map[dbus.ObjectPath]bool)

	for sig := range sigCh {
		if sig == nil || len(sig.Body) < 2 {
			continue
		}
		path := string(sig.Path)
		if !strings.HasPrefix(path, "/org/bluez/") || !strings.Contains(path, "/dev_") {
			continue
		}

		iface, ok := sig.Body[0].(string)
		if !ok || iface != "org.bluez.Device1" {
			continue
		}
		changed, ok := sig.Body[1].(map[string]dbus.Variant)
		if !ok {
			continue
		}

		// Keep cached name updated whenever Alias or Name changes
		for _, prop := range []string{"Alias", "Name"} {
			if v, exists := changed[prop]; exists {
				if s, ok := v.Value().(string); ok && strings.TrimSpace(s) != "" {
					deviceNames[sig.Path] = strings.TrimSpace(s)
					break
				}
			}
		}

		connVar, exists := changed["Connected"]
		if !exists {
			continue
		}
		isConnected, ok := connVar.Value().(bool)
		if !ok {
			continue
		}

		prev := deviceConn[sig.Path]
		if isConnected == prev {
			continue
		}
		deviceConn[sig.Path] = isConnected

		name := deviceNames[sig.Path]
		if name == "" {
			name = lookupDeviceName(conn, sig.Path)
			if name != "" {
				deviceNames[sig.Path] = name
			}
		}

		if isConnected {
			if name != "" {
				log.Printf("BT event: connected to %s (%s)", name, sig.Path)
				enqueueTTS("hu", "zí blútúsz divájsz iz szukszeszfully konnekt to  "+name)
			} else {
				log.Printf("BT event: connected (%s)", sig.Path)
				enqueueTTS("hu", "zí blútúsz divájsz iz szukszeszfully konnekt")
			}
		} else {
			if name != "" {
				log.Printf("BT event: disconnected from %s (%s)", name, sig.Path)
				enqueueTTS("hu", "zí blútúsz divájsz iz diszkonnekt from "+name)
			} else {
				log.Printf("BT event: disconnected (%s)", sig.Path)
				enqueueTTS("hu", "zí blútúsz divájsz iz diszkonnekt")
			}
		}
	}
}

func startBTAgent() {
	conn, err := dbus.SystemBus()
	if err != nil {
		log.Printf("BT agent: system bus error: %v", err)
		return
	}

	// Subscribe to PropertiesChanged before registering so we don't miss early events
	if err := conn.AddMatchSignal(
		dbus.WithMatchSender(bluezDest),
		dbus.WithMatchInterface("org.freedesktop.DBus.Properties"),
		dbus.WithMatchMember("PropertiesChanged"),
	); err != nil {
		log.Printf("BT agent: AddMatchSignal error: %v", err)
		return
	}
	sigCh := make(chan *dbus.Signal, 32)
	conn.Signal(sigCh)

	agent := &btAgent{conn: conn}
	if err := conn.Export(agent, agentPath, "org.bluez.Agent1"); err != nil {
		log.Printf("BT agent: export error: %v", err)
		return
	}

	mgr := conn.Object(bluezDest, "/org/bluez")
	if call := mgr.Call("org.bluez.AgentManager1.RegisterAgent", 0, dbus.ObjectPath(agentPath), "NoInputNoOutput"); call.Err != nil {
		log.Printf("BT agent: RegisterAgent error: %v", call.Err)
		return
	}
	if call := mgr.Call("org.bluez.AgentManager1.RequestDefaultAgent", 0, dbus.ObjectPath(agentPath)); call.Err != nil {
		log.Printf("BT agent: RequestDefaultAgent error: %v", call.Err)
		return
	}

	log.Println("BT agent: registered as default NoInputNoOutput agent")
	enqueueTTS("hu", "zí blútúsz divájsz iz redi tu pér")

	// Blocks for the lifetime of the daemon, keeping conn open
	monitorBTConnections(conn, sigCh)
}
