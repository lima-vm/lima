// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

#import <Foundation/Foundation.h>
#import <IOUSBHost/IOUSBHost.h>
#include <IOKit/IOCFPlugIn.h>
#include <CoreFoundation/CoreFoundation.h>
#include <pthread.h>
#include <signal.h>
#include "iokit_darwin.h"

#pragma clang diagnostic push
#pragma clang diagnostic ignored "-Wdeprecated-declarations"

// A signal on a thread blocked in IOKit aborts the call. Faults stay deliverable.
static void blockAsyncSignals(sigset_t *old) {
    sigset_t set;
    sigfillset(&set);
    sigdelset(&set, SIGSEGV);
    sigdelset(&set, SIGBUS);
    sigdelset(&set, SIGFPE);
    sigdelset(&set, SIGILL);
    sigdelset(&set, SIGABRT);
    sigdelset(&set, SIGTRAP);
    pthread_sigmask(SIG_BLOCK, &set, old);
}

#define MASKED(call) ({ sigset_t old_; blockAsyncSignals(&old_); int ret_ = (call); pthread_sigmask(SIG_SETMASK, &old_, NULL); ret_; })

kern_return_t usbDeviceIterator(io_iterator_t *iter) {
    CFMutableDictionaryRef match = IOServiceMatching("IOUSBHostDevice");
    return match ? IOServiceGetMatchingServices(kIOMainPortDefault, match, iter) : kIOReturnNoMemory;
}

static CFTypeRef regProp(io_service_t svc, const char *key) {
    CFStringRef k = CFStringCreateWithCString(kCFAllocatorDefault, key, kCFStringEncodingUTF8);
    CFTypeRef v = IORegistryEntryCreateCFProperty(svc, k, kCFAllocatorDefault, 0);
    CFRelease(k);
    return v;
}

int regUint(io_service_t svc, const char *key, uint32_t *out) {
    CFTypeRef v = regProp(svc, key);
    if (!v) return 0;
    SInt64 n = 0;
    int ok = CFGetTypeID(v) == CFNumberGetTypeID() && CFNumberGetValue(v, kCFNumberSInt64Type, &n);
    CFRelease(v);
    *out = (uint32_t)n;
    return ok;
}

void regString(io_service_t svc, const char *key, char *buf, int size) {
    CFTypeRef v = regProp(svc, key);
    if (!v) return;
    if (CFGetTypeID(v) != CFStringGetTypeID() || !CFStringGetCString(v, buf, size, kCFStringEncodingUTF8)) buf[0] = 0;
    CFRelease(v);
}

static int isOpenLeaf(io_object_t media) {
    CFTypeRef leaf = regProp(media, "Leaf"), open = regProp(media, "Open");
    int ret = leaf == kCFBooleanTrue && open == kCFBooleanTrue;
    if (leaf) CFRelease(leaf);
    if (open) CFRelease(open);
    return ret;
}

// A registry change under a walk ends it early and makes the iterator invalid, so walk again this many times.
enum { walkTries = 5 };

// A leaf IOMedia below svc with a client, such as a mounted volume. An error counts as yes.
int hasOpenMedia(io_service_t svc) {
    io_iterator_t iter;
    if (IORegistryEntryCreateIterator(svc, kIOServicePlane, kIORegistryIterateRecursively, &iter) != KERN_SUCCESS) return 1;
    int found = 0, valid = 0;
    for (int i = 0; !found && !valid && i < walkTries; i++) {
        IOIteratorReset(iter);
        for (io_object_t o; !found && (o = IOIteratorNext(iter)); IOObjectRelease(o)) {
            found = IOObjectConformsTo(o, "IOMedia") && isOpenLeaf(o);
        }
        valid = IOIteratorIsValid(iter);
    }
    IOObjectRelease(iter);
    return found || !valid;
}

// Writes the BSD names of the whole-disk IOMedia below svc into buf, separated by spaces.
// With mountedOnly, disks with nothing mounted are left out, so that a failed import does not mount them.
// Returns 0 if the registry kept changing, and the list may then miss a disk.
int usbDisks(io_service_t svc, bool mountedOnly, char *buf, size_t len) {
    buf[0] = 0;
    io_iterator_t iter;
    if (IORegistryEntryCreateIterator(svc, kIOServicePlane, kIORegistryIterateRecursively, &iter) != KERN_SUCCESS) return 0;
    int valid = 0;
    for (int i = 0; !valid && i < walkTries; i++) {
        buf[0] = 0;
        IOIteratorReset(iter);
        for (io_object_t o; (o = IOIteratorNext(iter)); IOObjectRelease(o)) {
            if (!IOObjectConformsTo(o, "IOMedia")) continue;
            CFTypeRef whole = regProp(o, "Whole"), name = regProp(o, "BSD Name");
            // A disk without a partition map is its own leaf.
            if (whole == kCFBooleanTrue && name && CFGetTypeID(name) == CFStringGetTypeID() && (!mountedOnly || isOpenLeaf(o) || hasOpenMedia(o))) {
                if (buf[0]) strlcat(buf, " ", len);
                size_t n = strlen(buf);
                CFStringGetCString(name, buf + n, len - n, kCFStringEncodingUTF8);
            }
            if (whole) CFRelease(whole);
            if (name) CFRelease(name);
        }
        valid = IOIteratorIsValid(iter);
    }
    IOObjectRelease(iter);
    return valid;
}

// The registry entry of the one port at locationID, and how many devices were connected to it so far.
// A re-enumeration is no new connection, as measured on ports of a Mac and of a hub.
// The statistics keys are not in the SDK, so a miss returns 0.
int portConnects(uint32_t locationID, uint64_t *port, uint64_t *connects) {
    CFMutableDictionaryRef match = IOServiceMatching("AppleUSBHostPort");
    if (!match) return 0;
    CFNumberRef loc = CFNumberCreate(kCFAllocatorDefault, kCFNumberSInt32Type, &locationID);
    CFDictionaryRef props = CFDictionaryCreate(kCFAllocatorDefault, (const void *[]){CFSTR("locationID")}, (const void *[]){loc}, 1,
        &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
    CFDictionarySetValue(match, CFSTR(kIOPropertyMatchKey), props);
    CFRelease(props);
    CFRelease(loc);
    io_iterator_t iter;
    if (IOServiceGetMatchingServices(kIOMainPortDefault, match, &iter) != KERN_SUCCESS) return 0;
    int found = 0, ok = 0;
    for (io_object_t o; (o = IOIteratorNext(iter)); IOObjectRelease(o)) {
        if (found++) continue;
        CFTypeRef stats = regProp(o, "port-statistics");
        CFTypeRef n = stats && CFGetTypeID(stats) == CFDictionaryGetTypeID() ? CFDictionaryGetValue(stats, CFSTR("kPortStatConnectCount")) : NULL;
        ok = n && CFGetTypeID(n) == CFNumberGetTypeID() && CFNumberGetValue(n, kCFNumberSInt64Type, connects) &&
            IORegistryEntryGetRegistryEntryID(o, port) == KERN_SUCCESS;
        if (stats) CFRelease(stats);
    }
    IOObjectRelease(iter);
    return ok && found == 1;
}

IOUSBDeviceInterface320** openDeviceInterface(io_service_t svc) {
    IOCFPlugInInterface **plugin = NULL;
    SInt32 score;
    kern_return_t kr = IOCreatePlugInInterfaceForService(svc,
        kIOUSBDeviceUserClientTypeID, kIOCFPlugInInterfaceID, &plugin, &score);
    if (kr != KERN_SUCCESS || !plugin) return NULL;

    IOUSBDeviceInterface320 **iface = NULL;
    HRESULT res = (*plugin)->QueryInterface(plugin,
        CFUUIDGetUUIDBytes(kIOUSBDeviceInterfaceID320), (LPVOID *)&iface);
    (*plugin)->Release(plugin);
    return (res == 0 && iface) ? iface : NULL;
}

int deviceOpen(IOUSBDeviceInterface320 **dev) {
    return (*dev)->USBDeviceOpen(dev);
}

int deviceClose(IOUSBDeviceInterface320 **dev) {
    return (*dev)->USBDeviceClose(dev);
}

int deviceGetSpeed(IOUSBDeviceInterface320 **dev, uint8_t *speed) {
    return (*dev)->GetDeviceSpeed(dev, speed);
}

int deviceReEnumerate(IOUSBDeviceInterface320 **dev) {
    return MASKED((*dev)->USBDeviceReEnumerate(dev, 0));
}

// Sets cfg with interface matching off, so macOS drivers such as mass storage do not take the interfaces back.
// IOUSBLib has no such option. IOUSBHost's seize needs no root; the IOUSBLib open is closed around it.
// The reopen can lose to another client, so opened reports it apart from the configure result.
static int configureNoMatch(io_service_t svc, IOUSBDeviceInterface320 **dev, uint8_t cfg, int *opened) {
    (*dev)->USBDeviceClose(dev);
    int ret = 0;
    @autoreleasepool {
        NSError *err = nil;
        dispatch_queue_t q = dispatch_queue_create("lima.usbip.configure", NULL);
        IOUSBHostDevice *d = [[IOUSBHostDevice alloc] initWithIOService:svc options:IOUSBHostObjectInitOptionsDeviceSeize
                                                                  queue:q error:&err interestHandler:nil];
        if (!d) {
            ret = (int)err.code ?: kIOReturnError;
        } else {
            // Setting the active configuration again is a no-op, so drop to 0 first.
            if (![d configureWithValue:0 matchInterfaces:NO error:&err] || ![d configureWithValue:cfg matchInterfaces:NO error:&err]) ret = (int)err.code ?: kIOReturnError;
            // Surrender: no reset, and drivers are not re-registered for matching.
            [d destroyWithOptions:IOUSBHostObjectDestroyOptionsDeviceSurrender];
            [d release];
        }
        dispatch_release(q);
    }
    *opened = (*dev)->USBDeviceOpen(dev) == kIOReturnSuccess;
    return ret;
}

int deviceConfigureNoMatch(io_service_t svc, IOUSBDeviceInterface320 **dev, uint8_t cfg, int *opened) {
    return MASKED(configureNoMatch(svc, dev, cfg, opened));
}

int deviceSetConfiguration(IOUSBDeviceInterface320 **dev, uint8_t cfg) {
    return MASKED((*dev)->SetConfiguration(dev, cfg));
}

int deviceGetConfiguration(IOUSBDeviceInterface320 **dev, uint8_t *cfg) {
    return (*dev)->GetConfiguration(dev, cfg);
}

int deviceControlRequest(IOUSBDeviceInterface320 **dev,
    uint8_t bmReqType, uint8_t bReq, uint16_t wVal, uint16_t wIdx,
    void *data, uint16_t wLen, uint32_t timeoutMs, uint32_t *done) {
    IOUSBDevRequestTO req;
    req.bmRequestType = bmReqType;
    req.bRequest = bReq;
    req.wValue = wVal;
    req.wIndex = wIdx;
    req.wLength = wLen;
    req.pData = data;
    req.wLenDone = 0;
    req.noDataTimeout = 0;
    req.completionTimeout = timeoutMs;
    int ret = MASKED((*dev)->DeviceRequestTO(dev, &req));
    *done = req.wLenDone;
    return ret;
}

int deviceAbortPipeZero(IOUSBDeviceInterface320 **dev) {
    return (*dev)->USBDeviceAbortPipeZero(dev);
}

int deviceInterfaceIterator(IOUSBDeviceInterface320 **dev, io_iterator_t *iter) {
    IOUSBFindInterfaceRequest req;
    req.bInterfaceClass = req.bInterfaceSubClass = req.bInterfaceProtocol = req.bAlternateSetting = kIOUSBFindInterfaceDontCare;
    return (*dev)->CreateInterfaceIterator(dev, &req, iter);
}

void releaseDeviceInterface(IOUSBDeviceInterface320 **dev) {
    if (dev && *dev) {
        (*dev)->Release(dev);
    }
}

IOUSBInterfaceInterface300** openInterfaceInterface(io_service_t svc) {
    IOCFPlugInInterface **plugin = NULL;
    SInt32 score;
    kern_return_t kr = IOCreatePlugInInterfaceForService(svc,
        kIOUSBInterfaceUserClientTypeID, kIOCFPlugInInterfaceID, &plugin, &score);
    if (kr != KERN_SUCCESS || !plugin) return NULL;

    IOUSBInterfaceInterface300 **iface = NULL;
    HRESULT res = (*plugin)->QueryInterface(plugin,
        CFUUIDGetUUIDBytes(kIOUSBInterfaceInterfaceID300), (LPVOID *)&iface);
    (*plugin)->Release(plugin);
    return (res == 0 && iface) ? iface : NULL;
}

int interfaceOpen(IOUSBInterfaceInterface300 **intf) {
    return (*intf)->USBInterfaceOpen(intf);
}

int interfaceClose(IOUSBInterfaceInterface300 **intf) {
    return (*intf)->USBInterfaceClose(intf);
}

int interfaceSetAltSetting(IOUSBInterfaceInterface300 **intf, uint8_t alt) {
    return MASKED((*intf)->SetAlternateInterface(intf, alt));
}

int interfaceGetNumEndpoints(IOUSBInterfaceInterface300 **intf, uint8_t *num) {
    return (*intf)->GetNumEndpoints(intf, num);
}

int interfaceGetPipeProperties(IOUSBInterfaceInterface300 **intf,
    uint8_t pipeRef, uint8_t *direction, uint8_t *number,
    uint8_t *transferType, uint16_t *maxPacketSize, uint8_t *interval) {
    return (*intf)->GetPipeProperties(intf, pipeRef, direction, number,
        transferType, maxPacketSize, interval);
}

// GetPipeProperties scales its size with burst and SetPipePolicy; this is the raw wMaxPacketSize.
// If a lookup fails, mps keeps that scaled size and not 0: it is a multiple of the raw one, so a zero-length
// packet is at most left out, as with 0, and it is the raw one for an endpoint without burst.
void interfaceRawMaxPacket(IOUSBInterfaceInterface300 **intf, uint8_t dir, uint8_t num, uint16_t *mps) {
    UInt8 alt, type, interval;
    if ((*intf)->GetAlternateSetting(intf, &alt) == kIOReturnSuccess) {
        (*intf)->GetEndpointProperties(intf, alt, num, dir, &type, mps, &interval);
    }
}

int interfaceReadPipe(IOUSBInterfaceInterface300 **intf,
    uint8_t pipeRef, void *buf, uint32_t *size) {
    return MASKED((*intf)->ReadPipe(intf, pipeRef, buf, size));
}

int interfaceWritePipe(IOUSBInterfaceInterface300 **intf,
    uint8_t pipeRef, void *buf, uint32_t size) {
    return MASKED((*intf)->WritePipe(intf, pipeRef, buf, size));
}

int interfaceAbortPipe(IOUSBInterfaceInterface300 **intf, uint8_t pipeRef) {
    return (*intf)->AbortPipe(intf, pipeRef);
}

int interfaceClearStall(IOUSBInterfaceInterface300 **intf, uint8_t pipeRef) {
    return MASKED((*intf)->ClearPipeStallBothEnds(intf, pipeRef));
}

int interfaceNumber(IOUSBInterfaceInterface300 **intf, uint8_t *num) {
    return (*intf)->GetInterfaceNumber(intf, num);
}

void retainInterfaceInterface(IOUSBInterfaceInterface300 **intf) {
    (*intf)->AddRef(intf);
}

void releaseInterfaceInterface(IOUSBInterfaceInterface300 **intf) {
    if (intf && *intf) {
        (*intf)->Release(intf);
    }
}

#pragma clang diagnostic pop
