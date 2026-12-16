#![allow(non_camel_case_types, non_snake_case)]

use std::collections::HashMap;
use std::ffi::{c_char, c_void, CStr};
use std::sync::{Mutex, OnceLock};

type VkResult = i32;
type VkInstance = usize;
type VkPhysicalDevice = usize;
type PfnVoid = *const c_void;

const VK_SUCCESS: VkResult = 0;
const VK_ERROR_INITIALIZATION_FAILED: VkResult = -3;
const VK_STRUCTURE_TYPE_LOADER_INSTANCE_CREATE_INFO: u32 = 47;
const VK_LAYER_LINK_INFO: u32 = 0;
const LAYER_NEGOTIATE_INTERFACE_STRUCT: u32 = 1;
const AMD_VENDOR_ID: u32 = 0x1002;
const VK_PHYSICAL_DEVICE_TYPE_INTEGRATED_GPU: u32 = 1;
const VK_PHYSICAL_DEVICE_TYPE_DISCRETE_GPU: u32 = 2;

type PfnGetInstanceProcAddr = unsafe extern "system" fn(VkInstance, *const c_char) -> PfnVoid;
type PfnCreateInstance = unsafe extern "system" fn(*const VkInstanceCreateInfo, *const c_void, *mut VkInstance) -> VkResult;
type PfnDestroyInstance = unsafe extern "system" fn(VkInstance, *const c_void);
type PfnEnumeratePhysicalDevices = unsafe extern "system" fn(VkInstance, *mut u32, *mut VkPhysicalDevice) -> VkResult;
type PfnEnumeratePhysicalDeviceGroups = unsafe extern "system" fn(VkInstance, *mut u32, *mut VkPhysicalDeviceGroupProperties) -> VkResult;
type PfnGetPhysicalDeviceProperties = unsafe extern "system" fn(VkPhysicalDevice, *mut VkPhysicalDeviceProperties);
type PfnGetPhysicalDeviceProperties2 = unsafe extern "system" fn(VkPhysicalDevice, *mut VkPhysicalDeviceProperties2);

#[repr(C)]
struct VkInstanceCreateInfo {
    sType: u32,
    pNext: *const c_void,
    flags: u32,
    pApplicationInfo: *const c_void,
    enabledLayerCount: u32,
    ppEnabledLayerNames: *const *const c_char,
    enabledExtensionCount: u32,
    ppEnabledExtensionNames: *const *const c_char,
}

#[repr(C)]
struct VkLayerInstanceLink {
    pNext: *mut VkLayerInstanceLink,
    pfnNextGetInstanceProcAddr: Option<PfnGetInstanceProcAddr>,
    pfnNextGetPhysicalDeviceProcAddr: PfnVoid,
}

#[repr(C)]
struct VkLayerInstanceCreateInfo {
    sType: u32,
    pNext: *mut VkLayerInstanceCreateInfo,
    function: u32,
    pLayerInfo: *mut VkLayerInstanceLink,
}

#[repr(C)]
pub struct VkNegotiateLayerInterface {
    sType: u32,
    pNext: *mut c_void,
    loaderLayerInterfaceVersion: u32,
    pfnGetInstanceProcAddr: Option<PfnGetInstanceProcAddr>,
    pfnGetDeviceProcAddr: PfnVoid,
    pfnGetPhysicalDeviceProcAddr: PfnVoid,
}

#[repr(C)]
struct VkPhysicalDeviceProperties {
    apiVersion: u32,
    driverVersion: u32,
    vendorID: u32,
    deviceID: u32,
    deviceType: u32,
    rest: [u8; 804],
}

#[repr(C)]
struct VkPhysicalDeviceProperties2 {
    sType: u32,
    pNext: *mut c_void,
    properties: VkPhysicalDeviceProperties,
}

#[repr(C)]
struct VkPhysicalDeviceGroupProperties {
    sType: u32,
    pNext: *mut c_void,
    physicalDeviceCount: u32,
    physicalDevices: [VkPhysicalDevice; 32],
    subsetAllocation: u32,
}

#[derive(Clone, Copy)]
struct InstanceDispatch {
    next_gipa: PfnGetInstanceProcAddr,
    next_destroy: Option<PfnDestroyInstance>,
    next_enum_pd: Option<PfnEnumeratePhysicalDevices>,
    next_enum_pdg: Option<PfnEnumeratePhysicalDeviceGroups>,
    next_enum_pdg_khr: Option<PfnEnumeratePhysicalDeviceGroups>,
    next_get_props: Option<PfnGetPhysicalDeviceProperties>,
    next_get_props2: Option<PfnGetPhysicalDeviceProperties2>,
    next_get_props2_khr: Option<PfnGetPhysicalDeviceProperties2>,
}

struct State {
    instances: HashMap<usize, InstanceDispatch>,
    phys_to_inst: HashMap<usize, usize>,
}

static STATE: OnceLock<Mutex<State>> = OnceLock::new();

fn state() -> &'static Mutex<State> {
    STATE.get_or_init(|| {
        Mutex::new(State {
            instances: HashMap::new(),
            phys_to_inst: HashMap::new(),
        })
    })
}

#[inline]
unsafe fn dispatch_key(handle: usize) -> usize {
    if handle == 0 {
        0
    } else {
        *(handle as *const usize)
    }
}

unsafe fn next_gipa_for(inst: VkInstance) -> Option<PfnGetInstanceProcAddr> {
    let guard = state().lock().ok()?;
    let k = dispatch_key(inst);
    guard.instances.get(&inst).or_else(|| guard.instances.get(&k)).map(|d| d.next_gipa)
}

unsafe fn dispatch_for_pd(pd: VkPhysicalDevice) -> Option<InstanceDispatch> {
    let guard = state().lock().ok()?;
    let k = dispatch_key(pd);
    if let Some(&inst) = guard.phys_to_inst.get(&pd) {
        if let Some(d) = guard.instances.get(&inst) {
            return Some(*d);
        }
    }
    guard.instances.get(&k).copied().or_else(|| guard.instances.values().next().copied())
}

#[inline]
fn maybe_rewrite_props(props: &mut VkPhysicalDeviceProperties) {
    if props.vendorID == AMD_VENDOR_ID && props.deviceType == VK_PHYSICAL_DEVICE_TYPE_DISCRETE_GPU {
        props.deviceType = VK_PHYSICAL_DEVICE_TYPE_INTEGRATED_GPU;
    }
}

unsafe extern "system" fn layer_vkCreateInstance(
    pCreateInfo: *const VkInstanceCreateInfo,
    pAllocator: *const c_void,
    pInstance: *mut VkInstance,
) -> VkResult {
    if pCreateInfo.is_null() || pInstance.is_null() {
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    let mut layer_info: *mut VkLayerInstanceCreateInfo = (*pCreateInfo).pNext as *mut VkLayerInstanceCreateInfo;
    while !layer_info.is_null() {
        if (*layer_info).sType == VK_STRUCTURE_TYPE_LOADER_INSTANCE_CREATE_INFO
            && (*layer_info).function == VK_LAYER_LINK_INFO
        {
            break;
        }
        layer_info = (*layer_info).pNext;
    }
    if layer_info.is_null() || (*layer_info).pLayerInfo.is_null() {
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    let link = (*layer_info).pLayerInfo;
    let Some(next_gipa) = (*link).pfnNextGetInstanceProcAddr else {
        return VK_ERROR_INITIALIZATION_FAILED;
    };
    (*layer_info).pLayerInfo = (*link).pNext;

    let create_name = b"vkCreateInstance\0".as_ptr() as *const c_char;
    let next_create_ptr = next_gipa(0, create_name);
    if next_create_ptr.is_null() {
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    let next_create: PfnCreateInstance = std::mem::transmute(next_create_ptr);
    let res = next_create(pCreateInfo, pAllocator, pInstance);
    if res != VK_SUCCESS {
        return res;
    }

    let inst = *pInstance;
    let load = |name: &[u8]| -> PfnVoid { next_gipa(inst, name.as_ptr() as *const c_char) };
    let disp = InstanceDispatch {
        next_gipa,
        next_destroy: std::mem::transmute(load(b"vkDestroyInstance\0")),
        next_enum_pd: std::mem::transmute(load(b"vkEnumeratePhysicalDevices\0")),
        next_enum_pdg: std::mem::transmute(load(b"vkEnumeratePhysicalDeviceGroups\0")),
        next_enum_pdg_khr: std::mem::transmute(load(b"vkEnumeratePhysicalDeviceGroupsKHR\0")),
        next_get_props: std::mem::transmute(load(b"vkGetPhysicalDeviceProperties\0")),
        next_get_props2: std::mem::transmute(load(b"vkGetPhysicalDeviceProperties2\0")),
        next_get_props2_khr: std::mem::transmute(load(b"vkGetPhysicalDeviceProperties2KHR\0")),
    };
    if let Ok(mut guard) = state().lock() {
        guard.instances.insert(inst, disp);
        guard.instances.insert(dispatch_key(inst), disp);
    }
    VK_SUCCESS
}

unsafe extern "system" fn layer_vkDestroyInstance(instance: VkInstance, pAllocator: *const c_void) {
    let next_destroy = if let Ok(mut guard) = state().lock() {
        let k = dispatch_key(instance);
        let d = guard.instances.remove(&instance).or_else(|| guard.instances.remove(&k));
        guard.phys_to_inst.retain(|_, &mut v| v != instance);
        d.and_then(|x| x.next_destroy)
    } else {
        None
    };
    if let Some(f) = next_destroy {
        f(instance, pAllocator);
    }
}

unsafe extern "system" fn layer_vkEnumeratePhysicalDevices(
    instance: VkInstance,
    pPhysicalDeviceCount: *mut u32,
    pPhysicalDevices: *mut VkPhysicalDevice,
) -> VkResult {
    let next_fn = state().lock().ok().and_then(|g| g.instances.get(&instance).and_then(|d| d.next_enum_pd));
    let Some(f) = next_fn else { return VK_ERROR_INITIALIZATION_FAILED };
    let res = f(instance, pPhysicalDeviceCount, pPhysicalDevices);
    if (res == VK_SUCCESS || res == 5) && !pPhysicalDeviceCount.is_null() && !pPhysicalDevices.is_null() {
        let count = *pPhysicalDeviceCount as usize;
        if let Ok(mut guard) = state().lock() {
            for i in 0..count {
                guard.phys_to_inst.insert(*pPhysicalDevices.add(i), instance);
            }
        }
    }
    res
}

unsafe fn enum_groups_common(
    use_khr: bool,
    instance: VkInstance,
    pGroupCount: *mut u32,
    pGroupProps: *mut VkPhysicalDeviceGroupProperties,
) -> VkResult {
    let next_fn = state().lock().ok().and_then(|g| {
        g.instances.get(&instance).and_then(|d| if use_khr { d.next_enum_pdg_khr } else { d.next_enum_pdg })
    });
    let Some(f) = next_fn else { return VK_ERROR_INITIALIZATION_FAILED };
    let res = f(instance, pGroupCount, pGroupProps);
    if (res == VK_SUCCESS || res == 5) && !pGroupCount.is_null() && !pGroupProps.is_null() {
        let gcount = *pGroupCount as usize;
        if let Ok(mut guard) = state().lock() {
            for i in 0..gcount {
                let grp = &*pGroupProps.add(i);
                let pd_count = (grp.physicalDeviceCount as usize).min(32);
                for j in 0..pd_count {
                    guard.phys_to_inst.insert(grp.physicalDevices[j], instance);
                }
            }
        }
    }
    res
}

unsafe extern "system" fn layer_vkEnumeratePhysicalDeviceGroups(
    instance: VkInstance,
    pGroupCount: *mut u32,
    pGroupProps: *mut VkPhysicalDeviceGroupProperties,
) -> VkResult {
    enum_groups_common(false, instance, pGroupCount, pGroupProps)
}

unsafe extern "system" fn layer_vkEnumeratePhysicalDeviceGroupsKHR(
    instance: VkInstance,
    pGroupCount: *mut u32,
    pGroupProps: *mut VkPhysicalDeviceGroupProperties,
) -> VkResult {
    enum_groups_common(true, instance, pGroupCount, pGroupProps)
}

unsafe extern "system" fn layer_vkGetPhysicalDeviceProperties(
    pd: VkPhysicalDevice,
    pProperties: *mut VkPhysicalDeviceProperties,
) {
    if let Some(d) = dispatch_for_pd(pd) {
        if let Some(f) = d.next_get_props {
            f(pd, pProperties);
            if !pProperties.is_null() {
                maybe_rewrite_props(&mut *pProperties);
            }
        }
    }
}

unsafe extern "system" fn layer_vkGetPhysicalDeviceProperties2(
    pd: VkPhysicalDevice,
    pProperties: *mut VkPhysicalDeviceProperties2,
) {
    if let Some(d) = dispatch_for_pd(pd) {
        if let Some(f) = d.next_get_props2 {
            f(pd, pProperties);
            if !pProperties.is_null() {
                maybe_rewrite_props(&mut (*pProperties).properties);
            }
        }
    }
}

unsafe extern "system" fn layer_vkGetPhysicalDeviceProperties2KHR(
    pd: VkPhysicalDevice,
    pProperties: *mut VkPhysicalDeviceProperties2,
) {
    if let Some(d) = dispatch_for_pd(pd) {
        if let Some(f) = d.next_get_props2_khr.or(d.next_get_props2) {
            f(pd, pProperties);
            if !pProperties.is_null() {
                maybe_rewrite_props(&mut (*pProperties).properties);
            }
        }
    }
}

#[no_mangle]
pub unsafe extern "system" fn vkGetInstanceProcAddr(
    instance: VkInstance,
    pName: *const c_char,
) -> PfnVoid {
    if pName.is_null() {
        return std::ptr::null();
    }
    let name = CStr::from_ptr(pName).to_bytes();
    match name {
        b"vkGetInstanceProcAddr" => vkGetInstanceProcAddr as PfnVoid,
        b"vkCreateInstance" => layer_vkCreateInstance as PfnVoid,
        b"vkDestroyInstance" => layer_vkDestroyInstance as PfnVoid,
        b"vkEnumeratePhysicalDevices" => layer_vkEnumeratePhysicalDevices as PfnVoid,
        b"vkEnumeratePhysicalDeviceGroups" => layer_vkEnumeratePhysicalDeviceGroups as PfnVoid,
        b"vkEnumeratePhysicalDeviceGroupsKHR" => layer_vkEnumeratePhysicalDeviceGroupsKHR as PfnVoid,
        b"vkGetPhysicalDeviceProperties" => layer_vkGetPhysicalDeviceProperties as PfnVoid,
        b"vkGetPhysicalDeviceProperties2" => layer_vkGetPhysicalDeviceProperties2 as PfnVoid,
        b"vkGetPhysicalDeviceProperties2KHR" => layer_vkGetPhysicalDeviceProperties2KHR as PfnVoid,
        _ => {
            if let Some(next_gipa) = next_gipa_for(instance) {
                next_gipa(instance, pName)
            } else {
                std::ptr::null()
            }
        }
    }
}

#[no_mangle]
pub unsafe extern "system" fn vkNegotiateLoaderLayerInterfaceVersion(
    pVersionStruct: *mut VkNegotiateLayerInterface,
) -> VkResult {
    if pVersionStruct.is_null() || (*pVersionStruct).sType != LAYER_NEGOTIATE_INTERFACE_STRUCT {
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    if (*pVersionStruct).loaderLayerInterfaceVersion > 2 {
        (*pVersionStruct).loaderLayerInterfaceVersion = 2;
    }
    (*pVersionStruct).pfnGetInstanceProcAddr = Some(vkGetInstanceProcAddr);
    (*pVersionStruct).pfnGetDeviceProcAddr = std::ptr::null();
    (*pVersionStruct).pfnGetPhysicalDeviceProcAddr = std::ptr::null();
    VK_SUCCESS
}
