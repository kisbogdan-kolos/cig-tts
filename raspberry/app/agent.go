package main

import (
	"log"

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

func startBTAgent() {
	conn, err := dbus.SystemBus()
	if err != nil {
		log.Printf("BT agent: system bus error: %v", err)
		return
	}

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
}
