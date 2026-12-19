BR2_EXTERNAL := $(CURDIR)
OUT_DIR      := $(CURDIR)/output
DL_DIR       := $(CURDIR)/dl
DEFCONFIG    := $(CURDIR)/configs/cig_tts_defconfig
BR_MAKE      := $(MAKE) -C buildroot O=$(OUT_DIR) BR2_EXTERNAL=$(BR2_EXTERNAL) BR2_DL_DIR=$(DL_DIR)

.PHONY: defconfig init-rpi3 menuconfig savedefconfig build clean

# First-time bootstrap from upstream Pi 3 64-bit preset
init-rpi3:
	$(BR_MAKE) raspberrypi3_64_defconfig

# Load your version-controlled defconfig
defconfig:
	$(BR_MAKE) cig_tts_defconfig

menuconfig:
	$(BR_MAKE) menuconfig

# Write minimal config diff back into your git repo
savedefconfig:
	$(BR_MAKE) savedefconfig BR2_DEFCONFIG=$(DEFCONFIG)

build:
	$(BR_MAKE)

clean:
	rm -rf $(OUT_DIR)
