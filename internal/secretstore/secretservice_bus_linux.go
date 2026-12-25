//go:build linux

package secretstore

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/godbus/dbus/v5"
)

const (
	secretsBusName    = "org.freedesktop.secrets"
	secretsObjectPath = dbus.ObjectPath("/org/freedesktop/secrets")
	secretsService    = "org.freedesktop.Secret.Service"
	secretsCollection = "org.freedesktop.Secret.Collection"
	secretsItem       = "org.freedesktop.Secret.Item"
	secretsSession    = "org.freedesktop.Secret.Session"
)

type secretValue struct {
	Session     dbus.ObjectPath
	Parameters  []byte
	Value       []byte
	ContentType string
}

var errSecretServiceUnavailable = errors.New("secret service is unavailable")

func secretServiceUnavailable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errSecretServiceUnavailable) {
		return true
	}
	var dbusErr dbus.Error
	if errors.As(err, &dbusErr) {
		switch dbusErr.Name {
		case "org.freedesktop.DBus.Error.ServiceUnknown",
			"org.freedesktop.DBus.Error.NameHasNoOwner",
			"org.freedesktop.DBus.Error.NoServer",
			"org.freedesktop.DBus.Error.Disconnected":
			return true
		}
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "session bus") || strings.Contains(msg, "couldn't determine address of session bus")
}

func secretServiceMasterKey(account string, create bool) ([]byte, error) {
	conn, err := connectSessionBus()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errSecretServiceUnavailable, err)
	}
	defer conn.Close()

	session, err := openSecretSession(conn)
	if err != nil {
		return nil, err
	}
	defer closeSecretSession(conn, session)

	item, err := findSecretItem(conn, account)
	if err != nil {
		return nil, err
	}
	if item != "" {
		return readSecretItem(conn, session, item)
	}
	if !create {
		return nil, ErrUnavailable
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	if err := createSecretItem(conn, session, account, raw); err != nil {
		clear(raw)
		if item, findErr := findSecretItem(conn, account); findErr == nil && item != "" {
			return readSecretItem(conn, session, item)
		}
		return nil, err
	}
	return raw, nil
}

func connectSessionBus() (*dbus.Conn, error) {
	addr := os.Getenv("DBUS_SESSION_BUS_ADDRESS")
	if addr == "" {
		return nil, errSecretServiceUnavailable
	}
	conn, err := dbus.Connect(addr)
	if err != nil {
		return nil, err
	}
	return conn, nil
}

func openSecretSession(conn *dbus.Conn) (dbus.ObjectPath, error) {
	var output dbus.Variant
	var session dbus.ObjectPath
	obj := conn.Object(secretsBusName, secretsObjectPath)
	if err := obj.Call(secretsService+".OpenSession", 0, "plain", dbus.MakeVariant("")).Store(&output, &session); err != nil {
		return "", wrapSecretServiceError(err)
	}
	if session == "" || session == "/" {
		return "", ErrUnavailable
	}
	return session, nil
}

func closeSecretSession(conn *dbus.Conn, session dbus.ObjectPath) {
	_ = conn.Object(secretsBusName, session).Call(secretsSession+".Close", 0).Err
}

func findSecretItem(conn *dbus.Conn, account string) (dbus.ObjectPath, error) {
	var unlocked, locked []dbus.ObjectPath
	obj := conn.Object(secretsBusName, secretsObjectPath)
	if err := obj.Call(secretsService+".SearchItems", 0, secretAttributes(account)).Store(&unlocked, &locked); err != nil {
		return "", wrapSecretServiceError(err)
	}
	if len(unlocked) > 0 {
		return unlocked[0], nil
	}
	if len(locked) == 0 {
		return "", nil
	}
	var unlockedNow []dbus.ObjectPath
	var prompt dbus.ObjectPath
	paths := append(append([]dbus.ObjectPath{}, locked...), unlocked...)
	if err := obj.Call(secretsService+".Unlock", 0, paths).Store(&unlockedNow, &prompt); err != nil {
		return "", wrapSecretServiceError(err)
	}
	if prompt != "" && prompt != "/" {
		return "", ErrDenied
	}
	if len(unlockedNow) == 0 {
		return "", ErrDenied
	}
	return unlockedNow[0], nil
}

func readSecretItem(conn *dbus.Conn, session, item dbus.ObjectPath) ([]byte, error) {
	var secret secretValue
	if err := conn.Object(secretsBusName, item).Call(secretsItem+".GetSecret", 0, session).Store(&secret); err != nil {
		return nil, wrapSecretServiceError(err)
	}
	if len(secret.Value) != 32 {
		return nil, ErrCorrupt
	}
	return append([]byte(nil), secret.Value...), nil
}

func createSecretItem(conn *dbus.Conn, session dbus.ObjectPath, account string, raw []byte) error {
	collection, err := defaultSecretCollection(conn)
	if err != nil {
		return err
	}
	secret := secretValue{Session: session, Parameters: []byte{}, Value: raw, ContentType: "application/octet-stream"}
	props := map[string]dbus.Variant{
		secretsItem + ".Label":      dbus.MakeVariant("Reims-Go plugin secrets"),
		secretsItem + ".Attributes": dbus.MakeVariant(secretAttributes(account)),
	}
	var item, prompt dbus.ObjectPath
	if err := conn.Object(secretsBusName, collection).Call(secretsCollection+".CreateItem", 0, props, secret, false).Store(&item, &prompt); err != nil {
		return wrapSecretServiceError(err)
	}
	if prompt != "" && prompt != "/" {
		return ErrDenied
	}
	if item == "" || item == "/" {
		return ErrUnavailable
	}
	return nil
}

func defaultSecretCollection(conn *dbus.Conn) (dbus.ObjectPath, error) {
	var collection dbus.ObjectPath
	if err := conn.Object(secretsBusName, secretsObjectPath).Call(secretsService+".ReadAlias", 0, "default").Store(&collection); err != nil {
		return "", wrapSecretServiceError(err)
	}
	if collection == "" || collection == "/" {
		return "", ErrUnavailable
	}
	var locked bool
	variant, err := conn.Object(secretsBusName, collection).GetProperty(secretsCollection + ".Locked")
	if err == nil {
		_ = variant.Store(&locked)
		if locked {
			var unlocked []dbus.ObjectPath
			var prompt dbus.ObjectPath
			if err := conn.Object(secretsBusName, secretsObjectPath).Call(secretsService+".Unlock", 0, []dbus.ObjectPath{collection}).Store(&unlocked, &prompt); err != nil {
				return "", wrapSecretServiceError(err)
			}
			if prompt != "" && prompt != "/" {
				return "", ErrDenied
			}
		}
	}
	return collection, nil
}

func secretAttributes(account string) map[string]string {
	return map[string]string{
		"application":      "reims-go",
		"reims-go-account": account,
	}
}

func wrapSecretServiceError(err error) error {
	if err == nil {
		return nil
	}
	if secretServiceUnavailable(err) {
		return fmt.Errorf("%w: %v", errSecretServiceUnavailable, err)
	}
	var dbusErr dbus.Error
	if errors.As(err, &dbusErr) && strings.Contains(strings.ToLower(dbusErr.Name), "denied") {
		return ErrDenied
	}
	return fmt.Errorf("%w: %v", ErrUnavailable, err)
}
