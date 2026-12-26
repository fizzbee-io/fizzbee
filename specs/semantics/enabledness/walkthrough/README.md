# Enabledness.fizz, built up in five steps

Each file adds one idea to the one before; the last step of the walkthrough
is `../Enabledness.fizz`. `step4.fizz` FAILS on purpose: it checks the 0.x
flag at every yield, and the counterexample shows why the carry in
`step5.fizz` is needed.

```
./fizz specs/semantics/enabledness/walkthrough/step1.fizz   # PASSED
./fizz specs/semantics/enabledness/walkthrough/step2.fizz   # PASSED
./fizz specs/semantics/enabledness/walkthrough/step3.fizz   # PASSED
./fizz specs/semantics/enabledness/walkthrough/step4.fizz   # FAILED (on purpose)
./fizz specs/semantics/enabledness/walkthrough/step5.fizz   # PASSED
```
