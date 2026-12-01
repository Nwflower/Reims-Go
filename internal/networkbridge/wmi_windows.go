//go:build windows

package networkbridge

import (
	"fmt"
	"runtime"
	"strconv"
	"strings"

	"github.com/Nwflower/reims-go/internal/networkmsg"
	ole "github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"
)

// 直接调用 Windows CIM 提供程序，不启动脚本解释器。
type wmiClient struct{ services, locator *ole.IDispatch }
type wmiRow map[string]any

const rpcChangedMode = uintptr(0x80010106)

func initializeWMIThread() error {
	err := ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED)
	if code, ok := err.(*ole.OleError); ok && code.Code() == rpcChangedMode {
		// WebView2 在包初始化阶段已将主线程设为 STA；沿用现有模式并配对释放自己的引用。
		err = ole.CoInitializeEx(0, ole.COINIT_APARTMENTTHREADED)
	}
	if code, ok := err.(*ole.OleError); ok && code.Code() == 1 {
		return nil
	}
	return err
}

func connectWMI() (*wmiClient, error) {
	runtime.LockOSThread()
	if err := initializeWMIThread(); err != nil {
		runtime.UnlockOSThread()
		return nil, err
	}
	unknown, err := oleutil.CreateObject("WbemScripting.SWbemLocator")
	if err != nil {
		ole.CoUninitialize()
		runtime.UnlockOSThread()
		return nil, err
	}
	defer unknown.Release()
	locator, err := unknown.QueryInterface(ole.IID_IDispatch)
	if err != nil {
		ole.CoUninitialize()
		runtime.UnlockOSThread()
		return nil, err
	}
	v, err := oleutil.CallMethod(locator, "ConnectServer", ".", `ROOT\StandardCimv2`)
	if err != nil {
		locator.Release()
		ole.CoUninitialize()
		runtime.UnlockOSThread()
		return nil, err
	}
	return &wmiClient{services: v.ToIDispatch(), locator: locator}, nil
}

func (w *wmiClient) queryNamespace(namespace, class, where string, fields ...string) ([]wmiRow, error) {
	v, err := oleutil.CallMethod(w.locator, "ConnectServer", ".", namespace)
	if err != nil {
		return nil, err
	}
	defer v.Clear()
	other := &wmiClient{services: v.ToIDispatch()}
	return other.query(class, where, fields...)
}

func (w *wmiClient) close() {
	w.services.Release()
	w.locator.Release()
	ole.CoUninitialize()
	runtime.UnlockOSThread()
}

func variantValue(v *ole.VARIANT) any {
	if v.VT&ole.VT_ARRAY != 0 {
		return v.ToArray().ToValueArray()
	}
	return v.Value()
}
func stringValue(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}
func number(v any) int   { n, _ := strconv.Atoi(stringValue(v)); return n }
func boolean(v any) bool { return v == true || stringValue(v) == "1" }
func stringList(v any) []string {
	var result []string
	if values, ok := v.([]interface{}); ok {
		for _, value := range values {
			result = append(result, stringValue(value))
		}
	}
	return result
}
func wql(s string) string {
	return "'" + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), "'", `\'`) + "'"
}

func (w *wmiClient) query(class, where string, fields ...string) ([]wmiRow, error) {
	query := "SELECT " + strings.Join(append([]string{"__PATH"}, fields...), ",") + " FROM " + class
	if where != "" {
		query += " WHERE " + where
	}
	v, err := oleutil.CallMethod(w.services, "ExecQuery", query)
	if err != nil {
		return nil, networkmsg.Error("wmi_query", err, "name", class)
	}
	defer v.Clear()
	var rows []wmiRow
	err = oleutil.ForEach(v.ToIDispatch(), func(item *ole.VARIANT) error {
		defer item.Clear()
		row := wmiRow{}
		for _, field := range append([]string{"__PATH"}, fields...) {
			if field == "__PATH" {
				path, err := oleutil.GetProperty(item.ToIDispatch(), "Path_")
				if err != nil {
					return networkmsg.Error("wmi_path", err, "name", class)
				}
				value, err := oleutil.GetProperty(path.ToIDispatch(), "Path")
				path.Clear()
				if err != nil {
					return err
				}
				row[field] = variantValue(value)
				value.Clear()
				continue
			}
			value, err := oleutil.GetProperty(item.ToIDispatch(), field)
			if err != nil {
				return networkmsg.Error("wmi_field", err, "name", class, "field", field)
			}
			row[field] = variantValue(value)
			value.Clear()
		}
		rows = append(rows, row)
		return nil
	})
	return rows, err
}

func (w *wmiClient) method(row wmiRow, name string, props map[string]any) error {
	v, err := oleutil.CallMethod(w.services, "Get", stringValue(row["__PATH"]))
	if err != nil {
		return err
	}
	defer v.Clear()
	object := v.ToIDispatch()
	var input *ole.IDispatch
	if len(props) > 0 {
		methods, err := oleutil.GetProperty(object, "Methods_")
		if err != nil {
			return err
		}
		defer methods.Clear()
		method, err := oleutil.CallMethod(methods.ToIDispatch(), "Item", name)
		if err != nil {
			return err
		}
		defer method.Clear()
		parameters, err := oleutil.GetProperty(method.ToIDispatch(), "InParameters")
		if err != nil {
			return err
		}
		defer parameters.Clear()
		instance, err := oleutil.CallMethod(parameters.ToIDispatch(), "SpawnInstance_")
		if err != nil {
			return err
		}
		defer instance.Clear()
		input = instance.ToIDispatch()
		for key, value := range props {
			p, err := oleutil.PutProperty(input, key, value)
			if err != nil {
				return err
			}
			p.Clear()
		}
	}
	var result *ole.VARIANT
	if input == nil {
		result, err = oleutil.CallMethod(object, "ExecMethod_", name)
	} else {
		result, err = oleutil.CallMethod(object, "ExecMethod_", name, input)
	}
	if err != nil {
		return err
	}
	defer result.Clear()
	code, err := oleutil.GetProperty(result.ToIDispatch(), "ReturnValue")
	if err != nil {
		return err
	}
	defer code.Clear()
	if number(code.Value()) != 0 {
		return networkmsg.Error("wmi_status", nil, "name", name, "status", number(code.Value()))
	}
	return nil
}
