// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

// The fake IOKit device of the tests. See zz_fake_darwin.go.

#pragma once

#include <IOKit/IOKitLib.h>
#include <IOKit/usb/IOUSBLib.h>
#include <mach/mach.h>

typedef struct {
    IOReturn ioRet, openRet, devOpenRet;
    UInt32 ctrlDone;
    int block, unblock, blocked, aborted, missAborts, slowAbortUs;
    int aborts, opens, closes, clears, requests, writes, reenums, setConfigs;
    int lastAlt, lastIntf, lastPipe, lastSize;
    int completionTimeout, afterRelease, finalReleases;
    int numNubs, visible, curConfig;
} FakeState;

extern FakeState fakeState;

IOUSBDeviceInterface320 **fakeDev(void);
int fakeIOMaskHas(int sig);
void fakeLock(void);
IOUSBInterfaceInterface300 **fakeNub(int i);
void fakeReset(int n);
void fakeRetainService(mach_port_t p);
mach_port_t fakeService(void);
int fakeServiceRefs(mach_port_t p);
int fakeThreadMaskHas(int sig);
int fakeTookReEnum(IOUSBDeviceInterface320 **dev);
void fakeUnblock(void);
void fakeUnlock(void);
int fakeVisible(void);
