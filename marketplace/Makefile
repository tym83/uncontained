# The Cozystack catalog of this repository. NAME is its only directory in repos/.
NAME    := $(notdir $(wildcard repos/*))
COZYPKG ?= cozypkg
VERSION ?= dev
STAGE   ?= ../_output/catalog-$(VERSION)

.PHONY: help gen stage check validate

help:
	@echo "make gen        write the ApplicationDefinitions from appdefs.yaml and the schemas"
	@echo "make stage      make the tree that is published: $(STAGE)"
	@echo "make check      check a new staged tree, and break it to see the checks fail"
	@echo "make validate   run cozypkg validate on $(STAGE)"

gen:
	python3 tools/gen-appdefs.py repos/$(NAME)/packages/system/$(NAME)-rd

stage:
	tools/stage.sh $(STAGE) $(VERSION)

check:
	python3 tools/check.py
	python3 tools/check-injection.py --values '{"cluster":"c"}' --skip uncontained-handbook repos/*/packages/apps/*/

validate:
	$(COZYPKG) validate $(STAGE)
