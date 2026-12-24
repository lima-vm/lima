// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

#pragma once

#include <IOKit/IOKitLib.h>
#include <IOKit/usb/IOUSBLib.h>

kern_return_t usbDeviceIterator(io_iterator_t *iter);
int regUint(io_service_t svc, const char *key, uint32_t *out);
void regString(io_service_t svc, const char *key, char *buf, int size);
int hasOpenMedia(io_service_t svc);
void usbDisks(io_service_t svc, bool mountedOnly, char *buf, size_t len);
int portConnects(uint32_t locationID, uint64_t *port, uint64_t *connects);
IOUSBDeviceInterface320** openDeviceInterface(io_service_t svc);
int deviceOpen(IOUSBDeviceInterface320 **dev);
int deviceClose(IOUSBDeviceInterface320 **dev);
int deviceGetSpeed(IOUSBDeviceInterface320 **dev, uint8_t *speed);
int deviceReEnumerate(IOUSBDeviceInterface320 **dev);
int deviceConfigureNoMatch(io_service_t svc, IOUSBDeviceInterface320 **dev, uint8_t cfg, int *opened);
int deviceSetConfiguration(IOUSBDeviceInterface320 **dev, uint8_t cfg);
int deviceGetConfiguration(IOUSBDeviceInterface320 **dev, uint8_t *cfg);
int deviceControlRequest(IOUSBDeviceInterface320 **dev,
    uint8_t bmReqType, uint8_t bReq, uint16_t wVal, uint16_t wIdx,
    void *data, uint16_t wLen, uint32_t timeoutMs, uint32_t *done);
int deviceAbortPipeZero(IOUSBDeviceInterface320 **dev);
int deviceInterfaceIterator(IOUSBDeviceInterface320 **dev, io_iterator_t *iter);
void releaseDeviceInterface(IOUSBDeviceInterface320 **dev);
IOUSBInterfaceInterface300** openInterfaceInterface(io_service_t svc);
int interfaceOpen(IOUSBInterfaceInterface300 **intf);
int interfaceClose(IOUSBInterfaceInterface300 **intf);
int interfaceSetAltSetting(IOUSBInterfaceInterface300 **intf, uint8_t alt);
int interfaceGetNumEndpoints(IOUSBInterfaceInterface300 **intf, uint8_t *num);
int interfaceGetPipeProperties(IOUSBInterfaceInterface300 **intf,
    uint8_t pipeRef, uint8_t *direction, uint8_t *number,
    uint8_t *transferType, uint16_t *maxPacketSize, uint8_t *interval);
void interfaceRawMaxPacket(IOUSBInterfaceInterface300 **intf, uint8_t dir, uint8_t num, uint16_t *mps);
int interfaceReadPipe(IOUSBInterfaceInterface300 **intf,
    uint8_t pipeRef, void *buf, uint32_t *size);
int interfaceWritePipe(IOUSBInterfaceInterface300 **intf,
    uint8_t pipeRef, void *buf, uint32_t size);
int interfaceAbortPipe(IOUSBInterfaceInterface300 **intf, uint8_t pipeRef);
int interfaceClearStall(IOUSBInterfaceInterface300 **intf, uint8_t pipeRef);
int interfaceNumber(IOUSBInterfaceInterface300 **intf, uint8_t *num);
void retainInterfaceInterface(IOUSBInterfaceInterface300 **intf);
void releaseInterfaceInterface(IOUSBInterfaceInterface300 **intf);
