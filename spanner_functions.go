package spanalyzer

import (
	"fmt"
	"slices"
	"strings"

	googlesql "github.com/goccy/go-googlesql"
)

func (c *GoogleSQLCatalog) addSpannerFunctions() error {
	timestampType, err := c.TypeFactory.GetTimestamp()
	if err != nil {
		return err
	}
	if err := c.addScalarFunction("PENDING_COMMIT_TIMESTAMP", timestampType, functionArgs()); err != nil {
		return err
	}

	int64Type, err := c.TypeFactory.GetInt64()
	if err != nil {
		return err
	}

	boolType, err := c.TypeFactory.GetBool()
	if err != nil {
		return err
	}
	floatType, err := c.TypeFactory.GetFloat()
	if err != nil {
		return err
	}
	doubleType, err := c.TypeFactory.GetDouble()
	if err != nil {
		return err
	}
	stringType, err := c.TypeFactory.GetString()
	if err != nil {
		return err
	}
	bytesType, err := c.TypeFactory.GetBytes()
	if err != nil {
		return err
	}
	jsonType, err := c.TypeFactory.GetJson()
	if err != nil {
		return err
	}
	tokenlistType, err := c.TypeFactory.GetTokenlist()
	if err != nil {
		return err
	}
	int64ArrayType, err := c.TypeFactory.MakeArrayType2(int64Type)
	if err != nil {
		return err
	}
	floatArrayType, err := c.TypeFactory.MakeArrayType2(floatType)
	if err != nil {
		return err
	}
	doubleArrayType, err := c.TypeFactory.MakeArrayType2(doubleType)
	if err != nil {
		return err
	}
	stringArrayType, err := c.TypeFactory.MakeArrayType2(stringType)
	if err != nil {
		return err
	}
	bytesArrayType, err := c.TypeFactory.MakeArrayType2(bytesType)
	if err != nil {
		return err
	}
	tokenlistArrayType, err := c.TypeFactory.MakeArrayType2(tokenlistType)
	if err != nil {
		return err
	}
	distributionStructType, err := c.TypeFactory.MakeStructType2([]*googlesql.StructField{
		{Name: "COUNT", Type_: int64Type},
		{Name: "MEAN", Type_: doubleType},
		{Name: "SUM_OF_SQUARED_DEVIATION", Type_: doubleType},
		{Name: "NUM_FINITE_BUCKETS", Type_: int64Type},
		{Name: "GROWTH_FACTOR", Type_: doubleType},
		{Name: "SCALE", Type_: doubleType},
		{Name: "BUCKET_COUNTS", Type_: int64ArrayType},
	})
	if err != nil {
		return err
	}
	categoryStructType, err := c.TypeFactory.MakeStructType2([]*googlesql.StructField{
		{Type_: stringType},
		{Type_: stringType},
	})
	if err != nil {
		return err
	}
	namedCategoryStructType, err := c.TypeFactory.MakeStructType2([]*googlesql.StructField{
		{Name: "label", Type_: stringType},
		{Name: "description", Type_: stringType},
	})
	if err != nil {
		return err
	}
	categoryStructArrayType, err := c.TypeFactory.MakeArrayType2(categoryStructType)
	if err != nil {
		return err
	}
	namedCategoryStructArrayType, err := c.TypeFactory.MakeArrayType2(namedCategoryStructType)
	if err != nil {
		return err
	}

	if err := c.addScalarFunction("BIT_REVERSE", int64Type,
		functionArgs(int64Type),
		functionArgs(int64Type, boolType),
	); err != nil {
		return err
	}
	if err := c.addScalarFunction("GET_NEXT_SEQUENCE_VALUE", int64Type,
		[]functionArgSpec{{sequence: true}},
		functionArgs(stringType),
	); err != nil {
		return err
	}
	if err := c.addScalarFunction("GET_INTERNAL_SEQUENCE_STATE", int64Type,
		[]functionArgSpec{{sequence: true}},
		functionArgs(stringType),
	); err != nil {
		return err
	}
	if err := c.addScalarFunction("GET_TABLE_COLUMN_IDENTITY_STATE", int64Type, functionArgs(stringType)); err != nil {
		return err
	}
	if err := c.addScalarFunctionAtPath([]string{"SPANNER_SYS", "DISTRIBUTION_PERCENTILE"}, doubleType,
		functionArgs(distributionStructType, doubleType),
		functionArgs(stringType, doubleType),
	); err != nil {
		return err
	}
	// The statistics catalog exposes these two distribution representations.
	if err := c.addSpannerFunctionFallback([]string{"SPANNER_SYS", "DISTRIBUTION_AGG"}, googlesql.FunctionEnums_ModeAggregate,
		spannerFunctionOverload{result: distributionStructType, args: functionArgs(distributionStructType)},
		spannerFunctionOverload{result: stringType, args: functionArgs(stringType)},
	); err != nil {
		return err
	}
	if err := c.addScalarFunction("AI_CLASSIFY", stringType,
		functionArgs(stringType, stringArrayType),
		functionArgs(stringType, categoryStructArrayType),
		functionArgs(stringType, namedCategoryStructArrayType),
	); err != nil {
		return err
	}
	if err := c.addScalarFunction("AI_IF", boolType, functionArgs(stringType)); err != nil {
		return err
	}
	if err := c.addScalarFunction("AI_SCORE", doubleType, functionArgs(stringType)); err != nil {
		return err
	}
	if err := c.addScalarFunction("DEBUG_TOKENLIST", stringType, functionArgs(tokenlistType)); err != nil {
		return err
	}
	if err := c.addScalarFunction("SCORE", doubleType,
		functionArgs(tokenlistType, stringType),
		functionArgs(tokenlistType, stringType, stringType),
		functionArgs(tokenlistType, stringType, stringType, stringType),
		functionArgs(tokenlistType, stringType, stringType, stringType, boolType),
		functionArgs(tokenlistType, stringType, stringType, stringType, boolType, stringType),
		functionArgs(tokenlistType, stringType, stringType, stringType, boolType, stringType, jsonType),
	); err != nil {
		return err
	}
	if err := c.addScalarFunction("SCORE_NGRAMS", doubleType,
		functionArgs(tokenlistType, stringType),
		functionArgs(tokenlistType, stringType, stringType),
		functionArgs(tokenlistType, stringType, stringType, stringType),
		functionArgs(tokenlistType, stringType, stringType, stringType, stringType),
	); err != nil {
		return err
	}
	if err := c.addScalarFunction("SEARCH", boolType,
		functionArgs(tokenlistType, stringType),
		functionArgs(tokenlistType, stringType, stringType),
		functionArgs(tokenlistType, stringType, stringType, stringType),
		functionArgs(tokenlistType, stringType, stringType, stringType, boolType),
		functionArgs(tokenlistType, stringType, stringType, stringType, boolType, stringType),
	); err != nil {
		return err
	}
	if err := c.addScalarFunction("SEARCH_NGRAMS", boolType,
		functionArgs(tokenlistType, stringType),
		functionArgs(tokenlistType, stringType, stringType),
		functionArgs(tokenlistType, stringType, stringType, int64Type),
		functionArgs(tokenlistType, stringType, stringType, int64Type, doubleType),
	); err != nil {
		return err
	}
	if err := c.addScalarFunction("SEARCH_SUBSTRING", boolType,
		functionArgs(tokenlistType, stringType),
		functionArgs(tokenlistType, stringType, stringType),
		functionArgs(tokenlistType, stringType, stringType, stringType),
	); err != nil {
		return err
	}
	if err := c.addScalarFunction("SNIPPET", jsonType,
		functionArgs(stringType, stringType),
		functionArgs(stringType, stringType, stringType),
		functionArgs(stringType, stringType, stringType, boolType),
		functionArgs(stringType, stringType, stringType, boolType, stringType),
		functionArgs(stringType, stringType, stringType, boolType, stringType, int64Type),
		functionArgs(stringType, stringType, stringType, boolType, stringType, int64Type, int64Type),
		functionArgs(stringType, stringType, stringType, boolType, stringType, int64Type, int64Type, stringType),
	); err != nil {
		return err
	}

	if err := c.addScalarFunction("TOKEN", tokenlistType,
		functionArgs(bytesType),
		functionArgs(bytesArrayType),
		functionArgs(stringType),
		functionArgs(stringArrayType),
	); err != nil {
		return err
	}
	if err := c.addScalarFunction("TOKENIZE_BOOL", tokenlistType,
		functionArgs(boolType),
	); err != nil {
		return err
	}
	if err := c.addScalarFunction("TOKENIZE_FULLTEXT", tokenlistType,
		functionArgs(stringType),
		functionArgs(stringArrayType),
		functionArgs(stringType, stringType),
		functionArgs(stringArrayType, stringType),
		functionArgs(stringType, stringType, stringType),
		functionArgs(stringArrayType, stringType, stringType),
		functionArgs(stringType, stringType, stringType, stringType),
		functionArgs(stringArrayType, stringType, stringType, stringType),
		functionArgs(stringType, stringType, stringType, stringType, boolType),
		functionArgs(stringArrayType, stringType, stringType, stringType, boolType),
	); err != nil {
		return err
	}
	if err := c.addScalarFunction("TOKENIZE_JSON", tokenlistType, functionArgs(jsonType)); err != nil {
		return err
	}
	if err := c.addScalarFunction("TOKENIZE_NGRAMS", tokenlistType,
		functionArgs(stringType),
		functionArgs(stringArrayType),
		functionArgs(stringType, int64Type),
		functionArgs(stringArrayType, int64Type),
		functionArgs(stringType, int64Type, int64Type),
		functionArgs(stringArrayType, int64Type, int64Type),
		functionArgs(stringType, int64Type, int64Type, boolType),
		functionArgs(stringArrayType, int64Type, int64Type, boolType),
	); err != nil {
		return err
	}
	tokenizeNumberOverloads := tokenizeNumberFunctionArgs(int64Type, int64ArrayType, stringType, int64Type)
	tokenizeNumberOverloads = append(tokenizeNumberOverloads, tokenizeNumberFunctionArgs(floatType, floatArrayType, stringType, int64Type)...)
	tokenizeNumberOverloads = append(tokenizeNumberOverloads, tokenizeNumberFunctionArgs(doubleType, doubleArrayType, stringType, int64Type)...)
	if err := c.addScalarFunction("TOKENIZE_NUMBER", tokenlistType, tokenizeNumberOverloads...); err != nil {
		return err
	}
	if err := c.addScalarFunction("TOKENIZE_SUBSTRING", tokenlistType,
		functionArgs(stringType),
		functionArgs(stringArrayType),
		functionArgs(stringType, stringType),
		functionArgs(stringArrayType, stringType),
		functionArgs(stringType, stringType, int64Type),
		functionArgs(stringArrayType, stringType, int64Type),
		functionArgs(stringType, stringType, int64Type, int64Type),
		functionArgs(stringArrayType, stringType, int64Type, int64Type),
		functionArgs(stringType, stringType, int64Type, int64Type, stringArrayType),
		functionArgs(stringArrayType, stringType, int64Type, int64Type, stringArrayType),
		functionArgs(stringType, stringType, int64Type, int64Type, stringArrayType, stringType),
		functionArgs(stringArrayType, stringType, int64Type, int64Type, stringArrayType, stringType),
		functionArgs(stringType, stringType, int64Type, int64Type, stringArrayType, stringType, boolType),
		functionArgs(stringArrayType, stringType, int64Type, int64Type, stringArrayType, stringType, boolType),
		functionArgs(stringType, stringType, int64Type, int64Type, stringArrayType, stringType, boolType, boolType),
		functionArgs(stringArrayType, stringType, int64Type, int64Type, stringArrayType, stringType, boolType, boolType),
	); err != nil {
		return err
	}
	return c.addScalarFunction("TOKENLIST_CONCAT", tokenlistType, functionArgs(tokenlistArrayType))
}

type functionArgSpec struct {
	typ      googlesql.Googlesql_TypeNode
	sequence bool
}

type spannerFunctionOverload struct {
	result googlesql.Googlesql_TypeNode
	args   []functionArgSpec
}

func functionArgs(types ...googlesql.Googlesql_TypeNode) []functionArgSpec {
	args := make([]functionArgSpec, 0, len(types))
	for _, typ := range types {
		args = append(args, functionArgSpec{typ: typ})
	}
	return args
}

func (c *GoogleSQLCatalog) addScalarFunction(name string, resultType googlesql.Googlesql_TypeNode, overloads ...[]functionArgSpec) error {
	return c.addScalarFunctionAtPath([]string{name}, resultType, overloads...)
}

func (c *GoogleSQLCatalog) addScalarFunctionAtPath(namePath []string, resultType googlesql.Googlesql_TypeNode, overloads ...[]functionArgSpec) error {
	signatures := make([]spannerFunctionOverload, 0, len(overloads))
	for _, args := range overloads {
		signatures = append(signatures, spannerFunctionOverload{result: resultType, args: args})
	}
	return c.addSpannerFunction(namePath, googlesql.FunctionEnums_ModeScalar, signatures)
}

// Built-ins are loaded before the Spanner extensions. Preserve a native
// function when a newer frontend supplies it, including its own constraints.
func (c *GoogleSQLCatalog) addSpannerFunctionFallback(namePath []string, mode googlesql.FunctionEnums_Mode, overloads ...spannerFunctionOverload) error {
	defined, err := catalogHasFunction(c.SimpleCatalog, strings.Join(namePath, "."))
	if err != nil || defined {
		return err
	}
	if len(namePath) > 1 {
		prefix := strings.Join(namePath[:len(namePath)-1], ".")
		if catalog := c.simpleCatalogs[prefix]; catalog != nil {
			defined, err = catalogHasFunction(catalog, namePath[len(namePath)-1])
			if err != nil || defined {
				return err
			}
		}
	}
	return c.addSpannerFunction(namePath, mode, overloads)
}

func catalogHasFunction(catalog *googlesql.SimpleCatalog, name string) (bool, error) {
	names, err := catalog.FunctionNames()
	if err != nil {
		return false, fmt.Errorf("look up function %s: %w", name, err)
	}
	return slices.ContainsFunc(names, func(candidate string) bool { return strings.EqualFold(candidate, name) }), nil
}

func (c *GoogleSQLCatalog) addSpannerFunction(namePath []string, mode googlesql.FunctionEnums_Mode, overloads []spannerFunctionOverload) error {
	name := strings.Join(namePath, ".")
	signatures := make([]*googlesql.FunctionSignature, 0, len(overloads))
	for _, overload := range overloads {
		resultArg, err := newFunctionArgumentType(overload.result)
		if err != nil {
			return fmt.Errorf("function %s result: %w", name, err)
		}
		argTypes := make([]*googlesql.FunctionArgumentType, 0, len(overload.args))
		for _, arg := range overload.args {
			var argType *googlesql.FunctionArgumentType
			if arg.sequence {
				argType, err = googlesql.NewFunctionArgumentTypeAnySequence()
			} else {
				argType, err = newFunctionArgumentType(arg.typ)
			}
			if err != nil {
				return fmt.Errorf("function %s argument: %w", name, err)
			}
			argTypes = append(argTypes, argType)
		}
		signature, err := googlesql.NewFunctionSignature3(resultArg, argTypes, int64(googlesql.FunctionSignatureIdFnInvalidFunctionId))
		if err != nil {
			return fmt.Errorf("function %s signature: %w", name, err)
		}
		signatures = append(signatures, signature)
	}
	fn, err := googlesql.NewFunction(namePath, "Spanner", mode, signatures, nil)
	if err != nil {
		return fmt.Errorf("function %s: %w", name, err)
	}
	if err := c.SimpleCatalog.AddOwnedFunction(fn); err != nil {
		return err
	}
	if len(namePath) > 1 {
		prefix := strings.Join(namePath[:len(namePath)-1], ".")
		if catalog := c.simpleCatalogs[prefix]; catalog != nil {
			leafFn, err := googlesql.NewFunction(namePath[len(namePath)-1:], "Spanner", mode, signatures, nil)
			if err != nil {
				return fmt.Errorf("function %s: %w", name, err)
			}
			if err := catalog.AddOwnedFunction(leafFn); err != nil {
				return err
			}
		}
	}
	return nil
}

func newFunctionArgumentType(typ googlesql.Googlesql_TypeNode) (*googlesql.FunctionArgumentType, error) {
	opts, err := googlesql.NewFunctionArgumentTypeOptions()
	if err != nil {
		return nil, err
	}
	return googlesql.NewFunctionArgumentType(typ, opts, -1)
}

func tokenizeNumberFunctionArgs(scalarType, arrayType, stringType, int64Type googlesql.Googlesql_TypeNode) [][]functionArgSpec {
	return [][]functionArgSpec{
		functionArgs(scalarType),
		functionArgs(arrayType),
		functionArgs(scalarType, stringType),
		functionArgs(arrayType, stringType),
		functionArgs(scalarType, stringType, stringType),
		functionArgs(arrayType, stringType, stringType),
		functionArgs(scalarType, stringType, stringType, scalarType),
		functionArgs(arrayType, stringType, stringType, scalarType),
		functionArgs(scalarType, stringType, stringType, scalarType, scalarType),
		functionArgs(arrayType, stringType, stringType, scalarType, scalarType),
		functionArgs(scalarType, stringType, stringType, scalarType, scalarType, scalarType),
		functionArgs(arrayType, stringType, stringType, scalarType, scalarType, scalarType),
		functionArgs(scalarType, stringType, stringType, scalarType, scalarType, scalarType, int64Type),
		functionArgs(arrayType, stringType, stringType, scalarType, scalarType, scalarType, int64Type),
		functionArgs(scalarType, stringType, stringType, scalarType, scalarType, scalarType, int64Type, int64Type),
		functionArgs(arrayType, stringType, stringType, scalarType, scalarType, scalarType, int64Type, int64Type),
	}
}
