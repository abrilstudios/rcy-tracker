ATLANTIS ?= ../../atlantis
H = $(ATLANTIS)/Headless
E = $(ATLANTIS)/Plugin/Source/S950
SRC = render.cpp $(H)/S950Headless.cpp $(E)/Engine.cpp $(E)/Voice.cpp
rcy-render: $(SRC) $(wildcard $(H)/*.h $(E)/*.h)
	$(CXX) -std=c++17 -O3 -Wall -Wextra -I$(H) $(SRC) -o $@
.PHONY: test
test: rcy-render
	$(MAKE) -C $(H) s950_render
	python3 test.py $(H)/s950_render $(TRACKER)
